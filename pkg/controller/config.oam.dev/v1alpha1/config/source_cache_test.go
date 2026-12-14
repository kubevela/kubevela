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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
)

var _ = Describe("Config backed by a SourceDefinition", func() {
	ctx := context.Background()

	// The Config goes first, so the Secret's arrival is what enqueues it: the watch on
	// Secrets, not the Config's own create, is the path that reaches Reconcile.
	It("is left alone: its Secret is the source cache's, not an output to render", func() {
		cfg := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{
				Name: "source-cache-entry", Namespace: "default",
				Labels: map[string]string{apitypes.LabelSourceDefinitionName: "github-repo"},
			},
			Spec: configv1alpha1.ConfigSpec{
				PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "source-cache-entry", Key: "input-properties"}},
			},
		}
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: cfg.Name, Namespace: "default",
				Labels: map[string]string{apitypes.LabelSourceDefinitionName: "github-repo"},
			},
			Data: map[string][]byte{
				"input-properties": []byte(`{"stars":42}`),
				"extra":            []byte("kept"),
			},
		}
		Expect(k8sClient.Create(ctx, secret)).Should(Succeed())

		Consistently(func(g Gomega) {
			got := &corev1.Secret{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(secret), got)).Should(Succeed())
			g.Expect(got.ResourceVersion).Should(Equal(secret.ResourceVersion))
			gotCfg := &configv1alpha1.Config{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), gotCfg)).Should(Succeed())
			g.Expect(gotCfg.Status.Phase).Should(BeEmpty())
		}, 5*time.Second, 500*time.Millisecond).Should(Succeed())
	})

	// The label alone is not the cache's mark: anyone may set it on a Config of their own.
	It("still renders an ordinary Config that only carries the SourceDefinition label", func() {
		cfg := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{
				Name: "labelled-ordinary", Namespace: "default",
				Labels: map[string]string{apitypes.LabelSourceDefinitionName: "github-repo"},
			},
			Spec: configv1alpha1.ConfigSpec{Properties: rawExtension(map[string]string{"token": "value"})},
		}
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(cfg), configv1alpha1.ConfigPhaseAvailable, cfg)
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &corev1.Secret{})).Should(Succeed())
	})
})
