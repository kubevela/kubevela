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

package helm

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/kubevela/pkg/util/singleton"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/helmregistry"
)

var _ = Describe("credentials from a Helm registry", func() {
	var (
		scheme         *runtime.Scheme
		origKubeClient client.Client
		ctx            = context.Background()
	)

	registryConfigMap := func(registries ...helmregistry.Registry) *corev1.ConfigMap {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: helmregistry.ConfigMapName},
			Data:       map[string]string{},
		}
		for _, r := range registries {
			raw, err := json.Marshal(r)
			Expect(err).NotTo(HaveOccurred())
			cm.Data[r.Name] = string(raw)
		}
		return cm
	}
	basicSecret := func(ns, name, user, pass string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Type:       corev1.SecretTypeBasicAuth,
			Data:       map[string][]byte{"username": []byte(user), "password": []byte(pass)},
		}
	}
	jfrog := helmregistry.Registry{
		Name: "jfrog", URL: "oci://acme.jfrog.io/helm", Secret: "helm-registry-jfrog",
		Namespaces: []string{"team-a"},
	}
	cmRepo := helmregistry.Registry{
		Name: "cm", URL: "https://charts.example.com", Secret: "helm-registry-cm",
		Namespaces: []string{helmregistry.AllNamespaces},
	}
	withObjects := func(objs ...client.Object) {
		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build())
	}

	BeforeEach(func() {
		scheme = runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		origKubeClient = singleton.KubeClient.Get()
	})
	AfterEach(func() {
		singleton.KubeClient.Set(origKubeClient)
	})

	It("uses the registry's Secret when the chart sets no auth", func() {
		withObjects(registryConfigMap(jfrog), basicSecret(types.DefaultKubeVelaNS, "helm-registry-jfrog", "ci", "s3cret"))
		opt, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{Source: "oci://acme.jfrog.io/helm/podinfo"}, "team-a", "team-a", sourceTypeOCI)
		Expect(err).NotTo(HaveOccurred())
		Expect(opt).NotTo(BeNil())
		Expect(opt.Username).To(Equal("ci"))
		Expect(opt.Password).To(Equal("s3cret"))
	})

	It("still uses a registry's credentials when another entry is not valid JSON", func() {
		cm := registryConfigMap(jfrog)
		cm.Data["broken"] = "{"
		withObjects(cm, basicSecret(types.DefaultKubeVelaNS, "helm-registry-jfrog", "ci", "s3cret"))
		opt, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{Source: "oci://acme.jfrog.io/helm/podinfo"}, "team-a", "team-a", sourceTypeOCI)
		Expect(err).NotTo(HaveOccurred())
		Expect(opt).NotTo(BeNil())
		Expect(opt.Username).To(Equal("ci"))
	})

	It("matches a repo source on its repoURL", func() {
		withObjects(registryConfigMap(cmRepo), basicSecret(types.DefaultKubeVelaNS, "helm-registry-cm", "u", "p"))
		opt, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{Source: "podinfo", RepoURL: "https://charts.example.com"}, "any-ns", "any-ns", sourceTypeRepo)
		Expect(err).NotTo(HaveOccurred())
		Expect(opt).NotTo(BeNil())
		Expect(opt.Username).To(Equal("u"))
	})

	It("prefers the chart's own secretRef", func() {
		withObjects(registryConfigMap(jfrog),
			basicSecret(types.DefaultKubeVelaNS, "helm-registry-jfrog", "registry-user", "p"),
			basicSecret("team-a", "own", "own-user", "p"))
		opt, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{
			Source: "oci://acme.jfrog.io/helm/podinfo",
			Auth:   &AuthParams{SecretRef: &SecretRefParams{Name: "own"}},
		}, "team-a", "team-a", sourceTypeOCI)
		Expect(err).NotTo(HaveOccurred())
		Expect(opt.Username).To(Equal("own-user"))
	})

	It("sends nothing to a host no registry serves", func() {
		withObjects(registryConfigMap(jfrog), basicSecret(types.DefaultKubeVelaNS, "helm-registry-jfrog", "ci", "p"))
		opt, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{Source: "oci://evil.example.com/helm/podinfo"}, "team-a", "team-a", sourceTypeOCI)
		Expect(err).NotTo(HaveOccurred())
		Expect(opt).To(BeNil())
	})

	It("sends nothing to an Application outside the registry's namespaces", func() {
		withObjects(registryConfigMap(jfrog), basicSecret(types.DefaultKubeVelaNS, "helm-registry-jfrog", "ci", "p"))
		opt, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{Source: "oci://acme.jfrog.io/helm/podinfo"}, "team-b", "team-b", sourceTypeOCI)
		Expect(err).NotTo(HaveOccurred())
		Expect(opt).To(BeNil())
		tag, err := computeAuthCacheTag(ctx, &ChartSourceParams{Source: "oci://acme.jfrog.io/helm/podinfo"}, "team-b", "team-b")
		Expect(err).NotTo(HaveOccurred())
		Expect(tag).To(BeEmpty())
	})

	It("behaves as before when no registry is configured", func() {
		withObjects()
		opt, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{Source: "oci://acme.jfrog.io/helm/podinfo"}, "team-a", "team-a", sourceTypeOCI)
		Expect(err).NotTo(HaveOccurred())
		Expect(opt).To(BeNil())
	})

	It("pulls anonymously when the registries cannot be read, as before the feature", func() {
		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return errors.New("api server unreachable")
			},
		}).Build())
		params := &ChartSourceParams{Source: "oci://acme.jfrog.io/helm/podinfo"}
		opt, _, err := resolveHTTPOptions(ctx, params, "team-a", "team-a", sourceTypeOCI)
		Expect(err).NotTo(HaveOccurred())
		Expect(opt).To(BeNil())
		tag, err := computeAuthCacheTag(ctx, params, "team-a", "team-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(tag).To(BeEmpty())
	})

	It("names the registry when its Secret is missing", func() {
		withObjects(registryConfigMap(jfrog))
		_, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{Source: "oci://acme.jfrog.io/helm/podinfo"}, "team-a", "team-a", sourceTypeOCI)
		Expect(err).To(MatchError(And(
			ContainSubstring(`helm registry "jfrog"`),
			ContainSubstring(types.DefaultKubeVelaNS+"/helm-registry-jfrog"),
		)))
	})

	It("binds the chart cache to the registry's credentials, so rotating them refetches", func() {
		params := &ChartSourceParams{Source: "oci://acme.jfrog.io/helm/podinfo"}
		withObjects(registryConfigMap(jfrog), basicSecret(types.DefaultKubeVelaNS, "helm-registry-jfrog", "ci", "old"))
		before, err := computeAuthCacheTag(ctx, params, "team-a", "team-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(before).To(HaveLen(16))

		withObjects(registryConfigMap(jfrog), basicSecret(types.DefaultKubeVelaNS, "helm-registry-jfrog", "ci", "new"))
		after, err := computeAuthCacheTag(ctx, params, "team-a", "team-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(after).NotTo(Equal(before))
	})

	It("still refuses a chart secretRef outside the Application namespace", func() {
		withObjects(registryConfigMap(jfrog), basicSecret(types.DefaultKubeVelaNS, "helm-registry-jfrog", "ci", "p"))
		_, _, err := resolveHTTPOptions(ctx, &ChartSourceParams{
			Source: "oci://acme.jfrog.io/helm/podinfo",
			Auth:   &AuthParams{SecretRef: &SecretRefParams{Name: "helm-registry-jfrog", Namespace: types.DefaultKubeVelaNS}},
		}, "team-a", "team-a", sourceTypeOCI)
		Expect(err).To(MatchError(ContainSubstring("namespace MUST be in the Application namespace")))
	})
})

var _ = Describe("chartAuthSecret edge cases", func() {
	It("returns nothing for nil params", func() {
		Expect(chartAuthSecret(context.Background(), nil, nil, "ns")).To(BeNil())
	})

	It("reports a Secret read error that is not NotFound", func() {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		orig := singleton.KubeClient.Get()
		DeferCleanup(func() { singleton.KubeClient.Set(orig) })
		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return errors.New("forbidden")
				}
				return nil
			},
		}).Build())
		_, err := computeAuthCacheTag(context.Background(), &ChartSourceParams{
			Source: "oci://r.example.com/c",
			Auth:   &AuthParams{SecretRef: &SecretRefParams{Name: "creds"}},
		}, "app-ns", "app-ns")
		Expect(err).To(MatchError(ContainSubstring(`reading auth secret "app-ns/creds": forbidden`)))
	})
})
