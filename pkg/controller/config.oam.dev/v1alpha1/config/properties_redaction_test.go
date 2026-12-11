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

package config

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	icontext "github.com/oam-dev/kubevela/pkg/config/context"
	"github.com/oam-dev/kubevela/pkg/cue/script"
)

const secretMarker = "s3cr3t-marker-value"

// A template that echoes its parameter in its validation message, as a tenant's own template can.
const echoingTemplate = `
template: {
	parameter: {
		token: string
		port:  int
	}
	output: {
		apiVersion: "v1"
		kind:       "Secret"
		stringData: token: parameter.token
	}
	validation: $returns: {result: false, message: "rejected token \(parameter.token)"}
}
`

func TestRedactPropertiesError(t *testing.T) {
	ctx := context.Background()
	fromSecret := &configv1alpha1.Config{
		ObjectMeta: metav1.ObjectMeta{Name: "cfg", Namespace: "tenant"},
		Spec: configv1alpha1.ConfigSpec{
			PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "victim", Key: "creds"}},
		},
	}
	inline := fromSecret.DeepCopy()
	inline.Spec.PropertiesFrom = nil
	namespaceTmpl := &legacyconfig.ResolvedTemplate{Name: "echo", Namespace: "tenant", CUE: script.CUE(echoingTemplate)}
	systemTmpl := &legacyconfig.ResolvedTemplate{Name: "echo", Namespace: apitypes.DefaultKubeVelaNS, Scope: string(configv1alpha1.ConfigTemplateScopeSystem), CUE: script.CUE(echoingTemplate)}
	renderCtx := icontext.ConfigRenderContext{Name: "cfg", Namespace: "tenant"}

	t.Run("a schema mismatch names the field, not the value", func(t *testing.T) {
		_, err := renderTemplate(ctx, fromSecret, namespaceTmpl, map[string]interface{}{"token": "x", "port": secretMarker})
		require.Error(t, err)
		require.Contains(t, err.Error(), secretMarker, "precondition: the raw error carries the value")
		redacted := redactPropertiesError(fromSecret, namespaceTmpl, nil, err)
		assert.NotContains(t, redacted.Error(), secretMarker)
		assert.Contains(t, redacted.Error(), "port")
		assert.Contains(t, redacted.Error(), "victim")
	})

	t.Run("a namespace template's validation message is withheld", func(t *testing.T) {
		val, err := legacyconfig.RenderTemplate(ctx, namespaceTmpl.CUE, namespaceTmpl.ExpandedWriter, renderCtx, map[string]interface{}{"token": secretMarker, "port": 1})
		require.NoError(t, err)
		_, _, err = (&Reconciler{}).renderSecret(fromSecret, namespaceTmpl, val, nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), secretMarker)
		redacted := redactPropertiesError(fromSecret, namespaceTmpl, nil, err)
		assert.NotContains(t, redacted.Error(), secretMarker)
		assert.Contains(t, redacted.Error(), "validation")
	})

	t.Run("a system template's validation message is kept, with the properties in it masked", func(t *testing.T) {
		props := map[string]interface{}{"registry": "r.example", "auth": map[string]interface{}{"password": secretMarker}, "tags": []interface{}{"tag-marker"}, "n": "ab"}
		err := &legacyconfig.Validation{Message: "registry r.example answered 401 for " + secretMarker + " and tag-marker"}
		redacted := redactPropertiesError(fromSecret, systemTmpl, props, fmt.Errorf("wrapped: %w", err))
		assert.Contains(t, redacted.Error(), "answered 401")
		assert.NotContains(t, redacted.Error(), secretMarker)
		assert.NotContains(t, redacted.Error(), "tag-marker")
		assert.NotContains(t, redacted.Error(), "r.example")
		assert.Contains(t, redacted.Error(), "and", "short values are not masked: they would mangle the message")
	})

	t.Run("any other render error is withheld", func(t *testing.T) {
		redacted := redactPropertiesError(fromSecret, systemTmpl, nil, errors.New("conflicting values \""+secretMarker+"\" and int"))
		assert.NotContains(t, redacted.Error(), secretMarker)
	})

	t.Run("an output policy refusal keeps its message, values masked", func(t *testing.T) {
		props := map[string]interface{}{"name": secretMarker}
		err := &outputPolicyError{err: errors.New("output object ClusterRoleBinding " + secretMarker + " is cluster-scoped: a config's outputs live in its namespace")}
		redacted := redactPropertiesError(fromSecret, namespaceTmpl, props, fmt.Errorf("render: %w", err))
		assert.Contains(t, redacted.Error(), "is cluster-scoped: a config's outputs live in its namespace")
		assert.NotContains(t, redacted.Error(), secretMarker)
		assert.NotContains(t, redacted.Error(), "withheld")
	})

	t.Run("an apply error quoting a value is masked", func(t *testing.T) {
		props := map[string]interface{}{"token": secretMarker}
		err := errors.New(`Secret "cfg" is invalid: metadata.labels: Invalid value: "` + secretMarker + `": must be 63 characters or less`)
		masked := redactApplyError(fromSecret, props, nil, err)
		assert.NotContains(t, masked.Error(), secretMarker)
		assert.Contains(t, masked.Error(), "Invalid value")
		assert.Equal(t, err, redactApplyError(inline, props, nil, err), "inline properties are the author's own")
		plain := errors.New("conflict")
		assert.Equal(t, plain, redactApplyError(fromSecret, props, nil, plain))
	})

	t.Run("a value is masked in its escaped forms too", func(t *testing.T) {
		value := "s3cr3t\"r05q<&>"
		props := map[string]interface{}{"token": value}
		quoted := strconv.Quote(value)
		jsonForm, _ := json.Marshal(value)
		for _, msg := range []string{
			`labels: Invalid value: ` + quoted + `: must be short`,
			`denied: {"token":` + string(jsonForm) + `}`,
			`denied: ` + strconv.Quote(`{"token":`+string(jsonForm)+`}`),
		} {
			masked := redactApplyError(fromSecret, props, nil, errors.New(msg))
			for _, form := range []string{value, quoted[1 : len(quoted)-1], string(jsonForm[1 : len(jsonForm)-1]), "r05q"} {
				assert.NotContains(t, masked.Error(), form, msg)
			}
		}
	})

	t.Run("a value that contains another is masked whole", func(t *testing.T) {
		props := map[string]interface{}{"user": "r05adm", "token": "r05adm-S3cret!"}
		for i := 0; i < 20; i++ { // map order varies between runs
			masked := redactApplyError(fromSecret, props, nil, errors.New(`webhook denied: "r05adm-S3cret!"`))
			assert.NotContains(t, masked.Error(), "S3cret")
		}
	})

	t.Run("base64, JSON and non-string forms are masked", func(t *testing.T) {
		props := map[string]interface{}{"token": secretMarker, "pin": float64(918273), "nested": map[string]interface{}{"key": "inner-value-x"}}
		rendered := &corev1.Secret{Data: map[string][]byte{".dockerconfigjson": []byte(`{"auths":{"r":{"auth":"` + base64.StdEncoding.EncodeToString([]byte("u:"+secretMarker)) + `"}}}`)}}
		whole, _ := json.Marshal(props)
		for _, msg := range []string{
			"denied: data.token=" + base64.StdEncoding.EncodeToString([]byte(secretMarker)),
			"denied: data=" + base64.StdEncoding.EncodeToString(rendered.Data[".dockerconfigjson"]),
			"denied: properties=" + string(whole),
			"denied: pin 918273",
		} {
			masked := redactApplyError(fromSecret, props, rendered, errors.New(msg))
			assert.NotContains(t, masked.Error(), secretMarker, msg)
			assert.NotContains(t, masked.Error(), "918273", msg)
			assert.NotContains(t, masked.Error(), "inner-value-x", msg)
			assert.NotContains(t, masked.Error(), base64.StdEncoding.EncodeToString([]byte(secretMarker)), msg)
			assert.NotContains(t, masked.Error(), base64.StdEncoding.EncodeToString(rendered.Data[".dockerconfigjson"]), msg)
		}
	})

	t.Run("an API server's Invalid value is masked whatever its length", func(t *testing.T) {
		props := map[string]interface{}{"t": "ab!", "n": float64(7)}
		for _, msg := range []string{
			`Secret "cfg" is invalid: metadata.labels: Invalid value: "ab!": a valid label must be...`,
			`ConfigMap "o" is invalid: data.x: Invalid value: 7: must be a string`,
		} {
			masked := redactApplyError(fromSecret, props, nil, errors.New(msg))
			assert.NotContains(t, masked.Error(), "ab!", msg)
			assert.NotContains(t, masked.Error(), ": 7:", msg)
			assert.Contains(t, masked.Error(), `Invalid value: "<redacted>"`, msg)
		}
	})

	t.Run("a masked write conflict is still a conflict", func(t *testing.T) {
		props := map[string]interface{}{"name": secretMarker}
		err := apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, secretMarker, errors.New("the object has been modified"))
		masked := redactApplyError(fromSecret, props, nil, fmt.Errorf("apply output: %w", err))
		assert.NotContains(t, masked.Error(), secretMarker)
		assert.True(t, apierrors.IsConflict(masked), "markError requeues a conflict instead of reporting it")
		var status apierrors.APIStatus
		require.True(t, errors.As(masked, &status))
		assert.NotContains(t, status.Status().Message, secretMarker)
		assert.NotContains(t, fmt.Sprint(status.Status().Details), secretMarker)
	})

	t.Run("inline properties keep the full message", func(t *testing.T) {
		err := errors.New("conflicting values \"" + secretMarker + "\" and int")
		assert.Equal(t, err, redactPropertiesError(inline, namespaceTmpl, nil, err))
	})

	t.Run("a secret value that is not JSON is not echoed", func(t *testing.T) {
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "victim", Namespace: "tenant"}, Data: map[string][]byte{"creds": []byte(secretMarker)}}
		r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(k8sscheme.Scheme).WithObjects(secret).Build()}
		_, err := r.resolveProperties(ctx, fromSecret)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), secretMarker)
		assert.NotContains(t, err.Error(), "invalid character")
	})
}
