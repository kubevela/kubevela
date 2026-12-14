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
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
)

// Admission no longer reads a propertiesFrom Secret, so these are the only checks on it.
func TestResolvePropertiesFromSecret(t *testing.T) {
	fromCreds := &configv1alpha1.Config{
		ObjectMeta: metav1.ObjectMeta{Name: "cfg", Namespace: "default"},
		Spec: configv1alpha1.ConfigSpec{
			PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "creds"}},
		},
	}
	for _, tc := range []struct {
		name string
		data map[string][]byte
		want string
	}{
		{name: "missing key", data: map[string][]byte{"other-key": []byte("x")}, want: "has no key"},
		{name: "invalid JSON", data: map[string][]byte{"properties": []byte("not-json")}, want: "failed to decode properties from secret key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: "default"}, Data: tc.data}
			r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(k8sscheme.Scheme).WithObjects(secret).Build()}
			_, err := r.resolveProperties(context.TODO(), fromCreds)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
	t.Run("missing secret", func(t *testing.T) {
		r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(k8sscheme.Scheme).Build()}
		_, err := r.resolveProperties(context.TODO(), fromCreds)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to load spec.propertiesFrom secret")
	})
}
