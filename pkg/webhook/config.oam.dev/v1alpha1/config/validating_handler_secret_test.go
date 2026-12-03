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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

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
