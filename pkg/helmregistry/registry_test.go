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

package helmregistry

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/types"
)

func TestHelmRegistry(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Helm Registry Suite")
}

func reg(name, url string, namespaces ...string) Registry {
	if len(namespaces) == 0 {
		namespaces = []string{AllNamespaces}
	}
	return Registry{Name: name, URL: url, Secret: SecretPrefix + name, Namespaces: namespaces}
}

var _ = Describe("Match", func() {
	DescribeTable("picks the registry that serves a chart",
		func(registries []Registry, chartURL, namespace, want string) {
			got := Match(registries, chartURL, namespace)
			if want == "" {
				Expect(got).To(BeNil())
				return
			}
			Expect(got).NotTo(BeNil())
			Expect(got.Name).To(Equal(want))
		},
		Entry("an OCI chart under the registry path",
			[]Registry{reg("jfrog", "oci://acme.jfrog.io/helm")}, "oci://acme.jfrog.io/helm/podinfo", "team-a", "jfrog"),
		Entry("a Helm repository URL equal to the registry URL",
			[]Registry{reg("cm", "https://charts.example.com")}, "https://charts.example.com", "team-a", "cm"),
		Entry("a registry with no path covers the whole host",
			[]Registry{reg("cm", "https://charts.example.com/")}, "https://charts.example.com/stable/app-1.0.0.tgz", "team-a", "cm"),
		Entry("the host and scheme compare case-insensitively",
			[]Registry{reg("cm", "HTTPS://Charts.Example.com")}, "https://charts.example.com/x", "team-a", "cm"),
		Entry("the default port is the same origin",
			[]Registry{reg("cm", "https://charts.example.com:443")}, "https://charts.example.com/x", "team-a", "cm"),
		Entry("the longest path wins",
			[]Registry{reg("all", "oci://acme.jfrog.io"), reg("team", "oci://acme.jfrog.io/helm/team")},
			"oci://acme.jfrog.io/helm/team/app", "team-a", "team"),
		Entry("a path prefix must end on a segment boundary",
			[]Registry{reg("jfrog", "oci://acme.jfrog.io/helm")}, "oci://acme.jfrog.io/helm-private/app", "team-a", ""),
		Entry("another host never matches",
			[]Registry{reg("jfrog", "oci://acme.jfrog.io/helm")}, "oci://evil.example.com/helm/app", "team-a", ""),
		Entry("a host that only ends with the registry host never matches",
			[]Registry{reg("jfrog", "https://jfrog.io")}, "https://evil-jfrog.io/x", "team-a", ""),
		Entry("another port never matches",
			[]Registry{reg("cm", "https://charts.example.com")}, "https://charts.example.com:8443/x", "team-a", ""),
		Entry("another scheme never matches, so credentials never go over plain HTTP by accident",
			[]Registry{reg("cm", "https://charts.example.com")}, "http://charts.example.com/x", "team-a", ""),
		Entry("a registry outside the namespace scope is ignored",
			[]Registry{reg("jfrog", "oci://acme.jfrog.io/helm", "team-b")}, "oci://acme.jfrog.io/helm/app", "team-a", ""),
		Entry("an out-of-scope longer match falls back to an in-scope shorter one",
			[]Registry{reg("all", "oci://acme.jfrog.io"), reg("team-b-only", "oci://acme.jfrog.io/helm", "team-b")},
			"oci://acme.jfrog.io/helm/app", "team-a", "all"),
		Entry("a listed namespace is in scope",
			[]Registry{reg("jfrog", "oci://acme.jfrog.io/helm", "team-b", "team-a")}, "oci://acme.jfrog.io/helm/app", "team-a", "jfrog"),
		Entry("a bare chart name is not a URL",
			[]Registry{reg("cm", "https://charts.example.com")}, "podinfo", "team-a", ""),
		Entry("a .. segment cannot climb out of the registry path",
			[]Registry{reg("jfrog", "oci://acme.jfrog.io/helm")}, "oci://acme.jfrog.io/helm/../private/app", "team-a", ""),
		Entry("an encoded .. segment cannot climb out either",
			[]Registry{reg("jfrog", "oci://acme.jfrog.io/helm")}, "oci://acme.jfrog.io/helm/%2e%2e/private/app", "team-a", ""),
		Entry("equal paths tie-break by name",
			[]Registry{reg("zeta", "oci://acme.jfrog.io/helm"), reg("alpha", "oci://acme.jfrog.io/helm")},
			"oci://acme.jfrog.io/helm/app", "team-a", "alpha"),
	)
})

var _ = Describe("Registry.Validate", func() {
	It("accepts a complete registry", func() {
		Expect(reg("jfrog", "oci://acme.jfrog.io/helm").Validate()).To(Succeed())
	})

	DescribeTable("rejects",
		func(r Registry, msg string) {
			Expect(r.Validate()).To(MatchError(ContainSubstring(msg)))
		},
		Entry("a name that is not a DNS subdomain", Registry{Name: "Bad_Name", URL: "oci://h", Secret: "s", Namespaces: []string{"*"}}, "invalid registry name"),
		Entry("an unsupported scheme", Registry{Name: "r", URL: "ftp://h", Secret: "s", Namespaces: []string{"*"}}, "must use oci://"),
		Entry("a URL without a host", Registry{Name: "r", URL: "oci://", Secret: "s", Namespaces: []string{"*"}}, "has no host"),
		Entry("a URL with credentials in it", Registry{Name: "r", URL: "https://u:p@h", Secret: "s", Namespaces: []string{"*"}}, "must not carry credentials"),
		Entry("a dotted name", Registry{Name: "acme.jfrog", URL: "oci://h", Secret: "s", Namespaces: []string{"*"}}, "invalid registry name"),
		Entry("a name longer than a label value", Registry{Name: strings.Repeat("a", 64), URL: "oci://h", Secret: "s", Namespaces: []string{"*"}}, "invalid registry name"),
		Entry("a missing secret", Registry{Name: "r", URL: "oci://h", Namespaces: []string{"*"}}, "credentials secret is required"),
		Entry("no namespace scope", Registry{Name: "r", URL: "oci://h", Secret: "s"}, "set the namespaces"),
		Entry("an invalid namespace", Registry{Name: "r", URL: "oci://h", Secret: "s", Namespaces: []string{"Team A"}}, "invalid namespace"),
	)
})

var _ = Describe("the store", func() {
	var (
		ctx context.Context
		cli client.Client
	)
	BeforeEach(func() {
		ctx = context.Background()
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		cli = fake.NewClientBuilder().WithScheme(scheme).Build()
	})

	It("lists nothing when the ConfigMap does not exist", func() {
		registries, err := List(ctx, cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(registries).To(BeEmpty())
	})

	It("creates the ConfigMap, adds, replaces, lists in name order and deletes", func() {
		Expect(Put(ctx, cli, reg("zot", "oci://zot.local:5000/charts"))).To(Succeed())
		Expect(Put(ctx, cli, reg("cm", "https://charts.example.com", "team-a"))).To(Succeed())

		cm := &corev1.ConfigMap{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: ConfigMapName}, cm)).To(Succeed())
		Expect(cm.Data).To(HaveLen(2))

		replaced := reg("cm", "https://charts.example.com/stable", "team-a", "team-b")
		Expect(Put(ctx, cli, replaced)).To(Succeed())

		registries, err := List(ctx, cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(registries).To(Equal([]Registry{replaced, reg("zot", "oci://zot.local:5000/charts")}))

		removed, err := Delete(ctx, cli, "cm")
		Expect(err).NotTo(HaveOccurred())
		Expect(removed.Secret).To(Equal(SecretPrefix + "cm"))
		got, err := Get(ctx, cli, "zot")
		Expect(err).NotTo(HaveOccurred())
		Expect(got.URL).To(Equal("oci://zot.local:5000/charts"))
		_, err = Get(ctx, cli, "cm")
		Expect(err).To(MatchError(ContainSubstring(`helm registry "cm" not found`)))
	})

	It("refuses to store an invalid registry", func() {
		Expect(Put(ctx, cli, Registry{Name: "r", URL: "oci://h", Secret: "s"})).To(MatchError(ContainSubstring("set the namespaces")))
	})

	It("reports an entry that is not valid JSON", func() {
		Expect(cli.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: ConfigMapName},
			Data:       map[string]string{"broken": "{"},
		})).To(Succeed())
		_, err := List(ctx, cli)
		Expect(err).To(MatchError(ContainSubstring(`helm registry "broken"`)))
	})

	It("formats an unreadable-entries error that carries no causes", func() {
		Expect((&InvalidEntriesError{Names: []string{"x"}}).Error()).To(ContainSubstring("[x]"))
		Expect((&InvalidEntriesError{}).Error()).NotTo(BeEmpty())
	})

	It("still returns the valid registries next to an entry that is not valid JSON", func() {
		good, err := json.Marshal(Registry{URL: "oci://zot.local:5000/charts", Secret: SecretPrefix + "zot", Namespaces: []string{AllNamespaces}})
		Expect(err).NotTo(HaveOccurred())
		Expect(cli.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: ConfigMapName},
			Data:       map[string]string{"broken": "{", "zot": string(good)},
		})).To(Succeed())
		registries, err := List(ctx, cli)
		var invalid *InvalidEntriesError
		Expect(errors.As(err, &invalid)).To(BeTrue())
		Expect(invalid.Names).To(Equal([]string{"broken"}))
		Expect(registries).To(HaveLen(1))
		Expect(registries[0].Name).To(Equal("zot"))
	})
})

var _ = Describe("the store when the API server fails", func() {
	var ctx context.Context
	boom := errors.New("boom")
	failing := func(funcs interceptor.Funcs, objs ...client.Object) client.Client {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
	}
	failGet := interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
		return boom
	}}
	BeforeEach(func() { ctx = context.Background() })

	It("reports a read error from List, Get, Put and Delete", func() {
		cli := failing(failGet)
		_, err := List(ctx, cli)
		Expect(err).To(MatchError(ContainSubstring("reading Helm registries")))
		_, err = Get(ctx, cli, "x")
		Expect(err).To(MatchError(boom))
		Expect(Put(ctx, cli, reg("x", "oci://h"))).To(MatchError(boom))
		_, err = Delete(ctx, cli, "x")
		Expect(err).To(MatchError(boom))
	})

	It("fills in a ConfigMap that has no data", func() {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: ConfigMapName},
		}).Build()
		Expect(Put(ctx, cli, reg("x", "oci://h"))).To(Succeed())
		registries, err := List(ctx, cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(registries).To(HaveLen(1))
	})
})

var _ = Describe("Registry.Validate edge cases", func() {
	It("rejects an invalid secret name and an unparsable URL", func() {
		Expect(Registry{Name: "r", URL: "oci://h", Secret: "Bad_Secret", Namespaces: []string{"*"}}.Validate()).
			To(MatchError(ContainSubstring("invalid secret name")))
		Expect(Registry{Name: "r", URL: "oci://h/%zz", Secret: "s", Namespaces: []string{"*"}}.Validate()).
			To(MatchError(ContainSubstring("invalid URL")))
	})

	It("never matches an unparsable stored URL", func() {
		Expect(Match([]Registry{reg("bad", "oci://h/%zz")}, "oci://h/x", "ns")).To(BeNil())
	})
})

var _ = Describe("concurrent writers", func() {
	var ctx context.Context
	BeforeEach(func() { ctx = context.Background() })
	scheme := func() *runtime.Scheme {
		s := runtime.NewScheme()
		Expect(corev1.AddToScheme(s)).To(Succeed())
		return s
	}
	cmGR := schema.GroupResource{Resource: "configmaps"}

	It("retries an update that lost a race, in Put and in Delete", func() {
		armed, conflicts := true, 0
		cli := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: ConfigMapName},
		}).WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if armed {
					armed = false
					conflicts++
					return apierrors.NewConflict(cmGR, ConfigMapName, errors.New("changed"))
				}
				return c.Update(ctx, obj, opts...)
			},
		}).Build()
		Expect(Put(ctx, cli, reg("a", "oci://h"))).To(Succeed())
		Expect(conflicts).To(Equal(1), "Put retried")

		armed = true
		removed, err := Delete(ctx, cli, "a")
		Expect(err).NotTo(HaveOccurred())
		Expect(removed.Name).To(Equal("a"))
		Expect(conflicts).To(Equal(2), "Delete retried")
		registries, err := List(ctx, cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(registries).To(BeEmpty())
	})

	It("retries when another writer created the ConfigMap first", func() {
		raced := false
		cli := fake.NewClientBuilder().WithScheme(scheme()).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if !raced {
					raced = true
					// Another writer wins the create with its own registry.
					other := &corev1.ConfigMap{
						ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: ConfigMapName},
						Data:       map[string]string{"other": `{"url":"oci://o","secret":"s","namespaces":["*"]}`},
					}
					Expect(c.Create(ctx, other)).To(Succeed())
					return apierrors.NewAlreadyExists(cmGR, ConfigMapName)
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
		Expect(Put(ctx, cli, reg("mine", "oci://h"))).To(Succeed())
		registries, err := List(ctx, cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(registries).To(HaveLen(2), "neither writer's registry is lost")
	})
})
