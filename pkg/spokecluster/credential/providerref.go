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
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// The names below are the contract with cluster-gateway for a provider spoke.
// They are local constants on purpose: the cluster-gateway Go module pinned in
// go.mod predates the Provider credential type, and the pin must not move just
// to import four strings.
const (
	// GatewayCredentialTypeProvider is the value of the gateway Secret label
	// cluster.core.oam.dev/cluster-credential-type for a provider spoke. A
	// cluster-gateway that does not know it refuses the Secret, which is the
	// safe outcome: an existing value with no ca.crt would skip TLS verification.
	GatewayCredentialTypeProvider = "Provider"

	// GatewayEndpointTypeConst is the value of the gateway Secret label
	// cluster.core.oam.dev/cluster-endpoint-type that a provider spoke carries.
	// The Secret has no endpoint key, and the VirtualClusterClient of the
	// cluster-gateway module pinned in go.mod refuses a Secret that has neither
	// an endpoint nor this label: `vela cluster list` would leave the spoke out
	// and a topology policy could not target it. With the label that client
	// accepts the Secret and shows "Const" where the endpoint would be.
	GatewayEndpointTypeConst = "Const"

	// GatewaySecretKeyProvider is the gateway Secret data key holding the
	// provider name.
	GatewaySecretKeyProvider = "provider"
	// GatewaySecretKeyProviderConfig is the gateway Secret data key holding the
	// provider config as compact JSON.
	GatewaySecretKeyProviderConfig = "provider-config"

	// LabelKeyProviderRegistration labels the Secret that registers a
	// credential provider with cluster-gateway. Its value is the provider name.
	LabelKeyProviderRegistration = "cluster.core.oam.dev/cluster-credential-provider"
	// ProviderRegistrationNamePrefix starts the name of every registration
	// Secret. A SpokeCluster may not take such a name: its gateway Secret would
	// collide with a registration.
	ProviderRegistrationNamePrefix = "cluster-credential-provider-"
	// RegistrationKeySchema is the registration Secret data key holding the
	// provider's config schema (see CheckProviderConfig).
	RegistrationKeySchema = "schema.json"
	// RegistrationKeyIdentities is the registration Secret data key listing,
	// comma-separated, the identities the provider pod has. The webhook warns
	// when a config asks for an identity it does not list.
	RegistrationKeyIdentities = "identities"

	// ProviderNameKubeconfig is reserved: a kubeconfig spoke uses type
	// kubeconfig, never a credential provider of this name.
	ProviderNameKubeconfig = "kubeconfig"

	// AnnotationTokenRefreshInterval, AnnotationDescribeInterval and
	// AnnotationCARetention are the per-spoke settings of a provider spoke. Each
	// is a Go duration. They are annotations and not spec fields, so a change
	// makes no new generation. vela-cluster-core copies them from the
	// SpokeCluster to the same annotations on the gateway Secret, where
	// cluster-gateway reads them.
	AnnotationTokenRefreshInterval = "cluster.core.oam.dev/token-refresh-interval"
	AnnotationDescribeInterval     = "cluster.core.oam.dev/describe-interval"
	AnnotationCARetention          = "cluster.core.oam.dev/ca-retention"
)

// SettingAnnotations lists the provider spoke settings that are copied to the
// gateway Secret, in a fixed order.
var SettingAnnotations = []string{AnnotationTokenRefreshInterval, AnnotationDescribeInterval, AnnotationCARetention}

// SettingAnnotationsChanged reports whether any setting annotation differs
// between prev and next, including one added or removed.
func SettingAnnotationsChanged(prev, next map[string]string) bool {
	for _, key := range SettingAnnotations {
		p, inPrev := prev[key]
		n, inNext := next[key]
		if inPrev != inNext || p != n {
			return true
		}
	}
	return false
}

// ProviderRef is a credentialProvider spoke's credential in gateway form: the
// provider to ask and the config to hand it. It holds no credential.
type ProviderRef struct {
	// Name is the provider name, as registered with cluster-gateway.
	Name string
	// Config is the provider config as compact JSON with sorted keys, so the
	// same spec always produces the same bytes. cluster-gateway keys its
	// credential cache on a hash of this value.
	Config []byte
}

// ProviderRefFor returns the provider form of a credentialProvider credential,
// or nil for any other type. The inline config is used as is; configFrom is
// not merged here (MergedConfig does that). An unset config is the empty object.
//
// An error means the arm is missing, the name is empty, or the config is not
// a JSON object.
func ProviderRefFor(cred v1beta1.CredentialSpec) (*ProviderRef, error) {
	if cred.Type != v1beta1.CredentialTypeCredentialProvider {
		return nil, nil
	}
	p := cred.CredentialProvider
	if p == nil {
		return nil, fmt.Errorf("credential.credentialProvider is required when type is credentialProvider")
	}
	if p.Name == "" {
		return nil, fmt.Errorf("credential.credentialProvider.name is required")
	}
	raw := []byte("{}")
	if p.Config != nil {
		raw = p.Config.Raw
	}
	config, err := canonicalJSONObject(raw)
	if err != nil {
		return nil, fmt.Errorf("credential.credentialProvider.config: %w", err)
	}
	return &ProviderRef{Name: p.Name, Config: config}, nil
}

// ProviderName is the name a credential shows in tables and metric labels:
// the provider name for a credentialProvider spoke, the type otherwise.
func ProviderName(cred v1beta1.CredentialSpec) string {
	if cred.CredentialProvider != nil && cred.CredentialProvider.Name != "" {
		return cred.CredentialProvider.Name
	}
	return string(cred.Type)
}

// canonicalJSONObject re-encodes a JSON object compactly with sorted keys.
func canonicalJSONObject(raw []byte) ([]byte, error) {
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return nil, err
	}
	return encodeCanonicalJSON(obj)
}

// decodeJSONObject decodes a single JSON object. Numbers are kept as written rather than
// passed through float64.
func decodeJSONObject(raw []byte) (map[string]interface{}, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("must be a JSON object, got nothing")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]interface{}
	if err := dec.Decode(&obj); err != nil {
		return nil, fmt.Errorf("must be a JSON object: %w", err)
	}
	if obj == nil {
		return nil, fmt.Errorf("must be a JSON object, got null")
	}
	// dec.More reports false before a stray ']' or '}', so read one more token and
	// require end of input: anything else, even a lone closing bracket, is refused.
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("must be a single JSON object")
	}
	return obj, nil
}

// encodeCanonicalJSON encodes an object compactly with sorted keys. It escapes &, < and >
// as json.Marshal does, so the bytes match cluster-gateway's canonical form.
func encodeCanonicalJSON(obj map[string]interface{}) ([]byte, error) {
	return json.Marshal(obj)
}
