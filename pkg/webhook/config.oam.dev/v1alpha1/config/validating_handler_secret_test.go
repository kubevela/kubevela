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
	"testing"

	"github.com/stretchr/testify/assert"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
)

const secretMarker = "KIT-MARKER-1234"

// The admission request carries the caller's own word for who it is and which namespace
// the Config is in. Admission must not read a Secret on that word, or return anything
// derived from one: the Config controller reads it, as itself, once the Config is stored.
func TestHandle_PropertiesFromSecretIsNotReadAtAdmission(t *testing.T) {
	const controller = "system:serviceaccount:vela-system:kubevela-vela-core"
	victim := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "victim-creds", Namespace: "vela-system"},
		Data:       map[string][]byte{"properties": []byte(`{"token":"` + secretMarker + `"}`)},
	}
	templates := map[string]string{
		"the validation message echoes a property": `
template: {
	parameter: token: string
	validation: $returns: {
		result:  false
		message: parameter.token
	}
}
`,
		"the schema mismatch error quotes a property": `
template: {
	parameter: token: int
}
`,
		"the output decode error quotes a property": `
template: {
	parameter: token: string
	output: parameter.token
}
`,
	}
	for name, tmpl := range templates {
		t.Run(name, func(t *testing.T) {
			ct := &configv1alpha1.ConfigTemplate{
				ObjectMeta: metav1.ObjectMeta{Name: "probe", Namespace: "vela-system"},
				Spec:       configv1alpha1.ConfigTemplateSpec{Template: tmpl},
				Status:     configv1alpha1.ConfigTemplateStatus{Phase: configv1alpha1.ConfigTemplatePhaseAvailable},
			}
			secretReads := 0
			h := newInterceptedHandler(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*corev1.Secret); ok {
						secretReads++
					}
					return c.Get(ctx, key, obj, opts...)
				},
			}, ct, victim)
			h.ControllerUser = controller
			cfg := &configv1alpha1.Config{
				ObjectMeta: metav1.ObjectMeta{Name: "probe", Namespace: "vela-system"},
				Spec: configv1alpha1.ConfigSpec{
					TemplateRef:    &configv1alpha1.ConfigTemplateReference{Name: "probe", Namespace: "vela-system"},
					PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: victim.Name}},
				},
			}
			req := newRequest(t, admissionv1.Create, metav1.GroupVersionResource(configGVR), cfg)
			req.UserInfo = authenticationv1.UserInfo{Username: controller}
			resp := h.Handle(context.TODO(), req)
			assert.True(t, resp.Allowed, "the controller validates the properties once the Config is stored")
			if resp.Result != nil {
				assert.NotContains(t, resp.Result.Message, secretMarker)
			}
			assert.Zero(t, secretReads, "admission reads no Secret")
		})
	}
}

func propertiesFromConfig(secret string) *configv1alpha1.Config {
	return &configv1alpha1.Config{
		ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "wf-a"},
		Spec: configv1alpha1.ConfigSpec{
			TemplateRef:    &configv1alpha1.ConfigTemplateReference{Name: "t", Namespace: "wf-a"},
			PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: secret}},
		},
	}
}

// The controller reads a propertiesFrom Secret as itself and writes what it derives from the
// values to the Config's status. Naming a Secret therefore needs the same access as reading it.
func TestHandle_PropertiesFromSecretAccessReview(t *testing.T) {
	const controller = "system:serviceaccount:vela-system:kubevela-vela-core"
	gvr := metav1.GroupVersionResource(configGVR)
	tmpl := availableTemplate("t", "wf-a", configv1alpha1.ConfigTemplateScopeNamespace)
	secretGet := authorizationv1.ResourceAttributes{Verb: "get", Version: "v1", Resource: "secrets", Namespace: "wf-a", Name: "db"}
	handle := func(allowed bool, req admission.Request) (admission.Response, []authorizationv1.ResourceAttributes) {
		var reviews []authorizationv1.ResourceAttributes
		h := newInterceptedHandler(reviewing(allowed, &reviews), tmpl)
		h.ControllerUser = controller
		return h.Handle(context.TODO(), req), reviews
	}
	update := func(t *testing.T, oldCfg, cfg *configv1alpha1.Config) admission.Request {
		req := newRequest(t, admissionv1.Update, gvr, cfg)
		old := newRequest(t, admissionv1.Update, gvr, oldCfg)
		req.OldObject = old.Object
		return createdBy(req, "alice")
	}

	t.Run("create: a user who may not get the Secret is refused", func(t *testing.T) {
		resp, reviews := handle(false, createdBy(newRequest(t, admissionv1.Create, gvr, propertiesFromConfig("db")), "alice"))
		assert.False(t, resp.Allowed)
		assert.Contains(t, string(resp.Result.Message), "spec.propertiesFrom names secret wf-a/db, which alice may not get")
		assert.Equal(t, []authorizationv1.ResourceAttributes{secretGet}, reviews)
	})
	t.Run("create: a user who may get the Secret is admitted", func(t *testing.T) {
		resp, reviews := handle(true, createdBy(newRequest(t, admissionv1.Create, gvr, propertiesFromConfig("db")), "alice"))
		assert.True(t, resp.Allowed)
		assert.Equal(t, []authorizationv1.ResourceAttributes{secretGet}, reviews)
	})
	t.Run("create without a template: still reviewed", func(t *testing.T) {
		cfg := propertiesFromConfig("db")
		cfg.Spec.TemplateRef = nil
		resp, _ := handle(false, createdBy(newRequest(t, admissionv1.Create, gvr, cfg), "alice"))
		assert.False(t, resp.Allowed)
	})
	t.Run("the controller's own write is not reviewed", func(t *testing.T) {
		resp, reviews := handle(false, createdBy(newRequest(t, admissionv1.Create, gvr, propertiesFromConfig("db")), controller))
		assert.True(t, resp.Allowed)
		assert.Empty(t, reviews)
	})
	t.Run("update naming another Secret is reviewed", func(t *testing.T) {
		resp, reviews := handle(false, update(t, propertiesFromConfig("mine"), propertiesFromConfig("db")))
		assert.False(t, resp.Allowed)
		assert.Equal(t, []authorizationv1.ResourceAttributes{secretGet}, reviews)
	})
	t.Run("update moving inline properties to a Secret is reviewed", func(t *testing.T) {
		old := propertiesFromConfig("db")
		old.Spec.PropertiesFrom = nil
		old.Spec.Properties = rawExtension(map[string]string{"username": "alice"})
		resp, reviews := handle(false, update(t, old, propertiesFromConfig("db")))
		assert.False(t, resp.Allowed)
		assert.Len(t, reviews, 1)
	})
	t.Run("update keeping the same Secret is not reviewed again", func(t *testing.T) {
		cfg := propertiesFromConfig("db")
		cfg.Spec.Description = "changed"
		cfg.Spec.PropertiesFrom.SecretRef.Key = "other"
		resp, reviews := handle(false, update(t, propertiesFromConfig("db"), cfg))
		assert.True(t, resp.Allowed)
		assert.Empty(t, reviews)
	})
	t.Run("the review could not run: an error, not an admission", func(t *testing.T) {
		h := newInterceptedHandler(interceptor.Funcs{
			Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
				return assert.AnError
			},
		}, tmpl)
		resp := h.Handle(context.TODO(), createdBy(newRequest(t, admissionv1.Create, gvr, propertiesFromConfig("db")), "alice"))
		assert.False(t, resp.Allowed)
		assert.Equal(t, int32(500), resp.Result.Code)
	})
}
