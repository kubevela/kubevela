/*
Copyright 2026 The KubeVela Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package credential

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// defaultConfigKey is the key a configFrom reference reads when it names none. The CRD
// defaults it too; this covers objects that never went through the API server.
const defaultConfigKey = "config"

// ConfigRefNotFoundError reports a configFrom reference whose object, or whose key in
// that object, does not exist.
type ConfigRefNotFoundError struct {
	// Kind is ConfigMap or Secret.
	Kind      string
	Namespace string
	Name      string
	Key       string
	// KeyMissing is true when the object exists but has no such key.
	KeyMissing bool
}

func (e *ConfigRefNotFoundError) Error() string {
	if e.KeyMissing {
		return fmt.Sprintf("%s %s/%s has no key %q", e.Kind, e.Namespace, e.Name, e.Key)
	}
	return fmt.Sprintf("%s %s/%s not found", e.Kind, e.Namespace, e.Name)
}

// ConfigValueError reports a config value that is not a JSON or YAML object: a configFrom
// key, or the inline config. Its message never carries the value.
type ConfigValueError struct {
	msg string
}

func (e *ConfigValueError) Error() string { return e.msg }

// MergedConfig returns the provider config of a credentialProvider SpokeCluster as
// canonical JSON: each configFrom item in list order, then the inline config. Objects
// merge key by key; a later list or scalar replaces an earlier value. References are read
// from the SpokeCluster's namespace only.
//
// A missing object or key is a *ConfigRefNotFoundError and a value that is not a JSON or
// YAML object is a *ConfigValueError. Any other error is a failed read. No message carries
// the value.
func MergedConfig(ctx context.Context, reader client.Reader, sc *v1beta1.SpokeCluster) ([]byte, error) {
	p := sc.Spec.Credential.CredentialProvider
	if p == nil {
		return nil, fmt.Errorf("credential.credentialProvider is required when type is credentialProvider")
	}
	merged := map[string]interface{}{}
	for _, src := range p.ConfigFrom {
		raw, err := readConfigSource(ctx, reader, sc.Namespace, src)
		if err != nil {
			return nil, err
		}
		obj, err := decodeJSONObject(raw)
		if err != nil {
			// A YAML value; converted only when it is not JSON, so JSON numbers stay as written.
			if js, yerr := singleYAMLDocumentToJSON(raw); yerr == nil {
				obj, err = decodeJSONObject(js)
			}
		}
		if err != nil {
			kind, ref := configSourceRef(src)
			return nil, &ConfigValueError{msg: fmt.Sprintf("%s %s/%s key %q must hold a JSON or YAML object", kind, sc.Namespace, ref.Name, configKey(ref))}
		}
		mergeObject(merged, obj)
	}
	if p.Config != nil {
		obj, err := decodeJSONObject(p.Config.Raw)
		if err != nil {
			return nil, &ConfigValueError{msg: "credential.credentialProvider.config: " + err.Error()}
		}
		mergeObject(merged, obj)
	}
	return encodeCanonicalJSON(merged)
}

// singleYAMLDocumentToJSON converts a YAML value to JSON, refusing a value that holds
// more than one document: yaml.YAMLToJSON keeps only the first and would silently drop
// the rest. Documents that are empty or only comments do not count.
func singleYAMLDocumentToJSON(raw []byte) ([]byte, error) {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(raw)))
	var out []byte
	for {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		js, err := yaml.YAMLToJSON(doc)
		if err != nil {
			return nil, err
		}
		if string(bytes.TrimSpace(js)) == "null" {
			continue
		}
		if out != nil {
			return nil, fmt.Errorf("must be a single YAML document")
		}
		out = js
	}
	if out == nil {
		return []byte("null"), nil
	}
	return out, nil
}

func readConfigSource(ctx context.Context, reader client.Reader, namespace string, src v1beta1.ConfigSource) ([]byte, error) {
	kind, ref := configSourceRef(src)
	key := client.ObjectKey{Namespace: namespace, Name: ref.Name}
	notFound := &ConfigRefNotFoundError{Kind: kind, Namespace: namespace, Name: ref.Name, Key: configKey(ref)}
	var (
		value []byte
		found bool
		err   error
	)
	if src.SecretRef != nil {
		s := &corev1.Secret{}
		if err = reader.Get(ctx, key, s); err == nil {
			value, found = s.Data[notFound.Key]
		}
	} else {
		cm := &corev1.ConfigMap{}
		if err = reader.Get(ctx, key, cm); err == nil {
			var v string
			v, found = cm.Data[notFound.Key]
			value = []byte(v)
		}
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil, notFound
	case err != nil:
		return nil, fmt.Errorf("read %s %s/%s: %w", kind, namespace, ref.Name, err)
	case !found:
		notFound.KeyMissing = true
		return nil, notFound
	}
	return value, nil
}

// configSourceRef returns the kind and reference of a configFrom item. CEL and the webhook
// make sure exactly one reference is set.
func configSourceRef(src v1beta1.ConfigSource) (string, *v1beta1.ConfigKeyRef) {
	if src.SecretRef != nil {
		return "Secret", src.SecretRef
	}
	if src.ConfigMapRef != nil {
		return "ConfigMap", src.ConfigMapRef
	}
	return "ConfigMap", &v1beta1.ConfigKeyRef{}
}

func configKey(ref *v1beta1.ConfigKeyRef) string {
	if ref.Key == "" {
		return defaultConfigKey
	}
	return ref.Key
}

// mergeObject merges src into dst: objects key by key, anything else replaced.
func mergeObject(dst, src map[string]interface{}) {
	for k, v := range src {
		srcObj, srcIsObj := v.(map[string]interface{})
		dstObj, dstIsObj := dst[k].(map[string]interface{})
		if srcIsObj && dstIsObj {
			mergeObject(dstObj, srcObj)
			continue
		}
		dst[k] = v
	}
}
