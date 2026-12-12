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
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
)

// The catalog's grafana template is a system template whose outputs hold a cluster-scoped
// object. The specs store the template file the way an install does and render a Config from it.
var _ = Describe("The catalog's grafana config template", Ordered, func() {
	ctx := context.Background()
	grafanaGVK := schema.GroupVersionKind{Group: "o11y.prism.oam.dev", Version: "v1alpha1", Kind: "Grafana"}

	var (
		factory  legacyconfig.Factory
		template *legacyconfig.Template
	)

	BeforeAll(func() {
		// Prism serves Grafana from an aggregated API server; a cluster-scoped CRD stands in for it.
		crd := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "apiextensions.k8s.io/v1",
			"kind":       "CustomResourceDefinition",
			"metadata":   map[string]interface{}{"name": "grafanas.o11y.prism.oam.dev"},
			"spec": map[string]interface{}{
				"group": grafanaGVK.Group,
				"scope": "Cluster",
				"names": map[string]interface{}{"kind": "Grafana", "plural": "grafanas", "singular": "grafana", "listKind": "GrafanaList"},
				"versions": []interface{}{map[string]interface{}{
					"name": grafanaGVK.Version, "served": true, "storage": true,
					"schema": map[string]interface{}{"openAPIV3Schema": map[string]interface{}{
						"type": "object", "x-kubernetes-preserve-unknown-fields": true,
					}},
				}},
			},
		}}
		Expect(k8sClient.Create(ctx, crd)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, crd) })
		Eventually(func() error {
			list := &unstructured.UnstructuredList{}
			list.SetGroupVersionKind(grafanaGVK.GroupVersion().WithKind("GrafanaList"))
			return k8sClient.List(ctx, list)
		}, 30*time.Second, 500*time.Millisecond).Should(Succeed())

		content, err := os.ReadFile(filepath.Join("testdata", "catalog-grafana.cue"))
		Expect(err).NotTo(HaveOccurred())
		factory = legacyconfig.NewConfigFactory(k8sClient)
		template, err = factory.ParseTemplate(ctx, "grafana", content)
		Expect(err).NotTo(HaveOccurred())
		Expect(template.Name).To(Equal("grafana"))
	})

	// rendered creates a Config from the template and returns the Grafana it rendered.
	rendered := func(name string) *unstructured.Unstructured {
		GinkgoHelper()
		cfg := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: configv1alpha1.ConfigSpec{
				TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: "grafana", Namespace: apitypes.DefaultKubeVelaNS},
				Properties: rawExtension(map[string]interface{}{
					"endpoint": "https://grafana.example.test",
					"auth":     map[string]interface{}{"username": "admin", "password": "secret"},
				}),
			},
		}
		Expect(k8sClient.Create(ctx, cfg)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cfg) })

		var got configv1alpha1.Config
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(cfg), configv1alpha1.ConfigPhaseAvailable, &got)

		grafana := &unstructured.Unstructured{}
		grafana.SetGroupVersionKind(grafanaGVK)
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: name}, grafana)).To(Succeed())
		// cluster-scoped, so it outlives its Config
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, grafana) })
		return grafana
	}

	expectConnection := func(grafana *unstructured.Unstructured) {
		GinkgoHelper()
		endpoint, _, _ := unstructured.NestedString(grafana.Object, "spec", "endpoint")
		username, _, _ := unstructured.NestedString(grafana.Object, "spec", "access", "username")
		Expect(endpoint).To(Equal("https://grafana.example.test"))
		Expect(username).To(Equal("admin"))
	}

	It("renders its Grafana when stored as a legacy ConfigMap in vela-system, as 1.11 stores it", func() {
		Expect(factory.CreateOrUpdateConfigTemplate(ctx, apitypes.DefaultKubeVelaNS, template)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, template.ConfigMap))).To(Succeed())
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(template.ConfigMap), template.ConfigMap.DeepCopy()))
			}, 15*time.Second, 500*time.Millisecond).Should(BeTrue())
		})

		expectConnection(rendered("grafana-from-legacy"))
	})

	It("renders its Grafana when stored as a ConfigTemplate in vela-system", func() {
		Expect(factory.CreateOrUpdateConfigTemplateCR(ctx, apitypes.DefaultKubeVelaNS, template)).To(Succeed())
		ct := &configv1alpha1.ConfigTemplate{ObjectMeta: metav1.ObjectMeta{Name: "grafana", Namespace: apitypes.DefaultKubeVelaNS}}
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, ct) })
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ct), ct)).To(Succeed())
			g.Expect(ct.Status.Phase).To(Equal(configv1alpha1.ConfigTemplatePhaseAvailable))
			g.Expect(ct.Spec.Scope).To(Equal(configv1alpha1.ConfigTemplateScopeSystem))
		}, 15*time.Second, time.Second).Should(Succeed())

		expectConnection(rendered("grafana-from-template"))
	})
})
