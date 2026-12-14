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
	"net/http"
	"net/http/httptest"
	"sync/atomic"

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
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

var _ = Describe("chart credentials stay with their origin", func() {
	var (
		scheme *runtime.Scheme
		orig   client.Client
	)
	BeforeEach(func() {
		scheme = runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		orig = singleton.KubeClient.Get()
	})
	AfterEach(func() { singleton.KubeClient.Set(orig) })

	creds := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: "team-a"},
		Type:       corev1.SecretTypeBasicAuth,
		Data:       map[string][]byte{"username": []byte("ci"), "password": []byte("s3cret")},
	}
	// serve returns a repo server whose index points the chart at downloadBase,
	// and records whether the index request carried credentials.
	index := func(downloadURL string) string {
		return "apiVersion: v1\nentries:\n  app:\n    - name: app\n      version: 1.0.0\n      urls:\n        - " + downloadURL + "\n"
	}

	It("does not send repository credentials to a download host on another origin", func() {
		var leaked atomic.Bool
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				leaked.Store(true)
			}
			_, _ = w.Write(createMinimalChartArchive("app", "1.0.0"))
		}))
		defer other.Close()
		repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(index(other.URL + "/app-1.0.0.tgz")))
		}))
		defer repo.Close()

		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(creds.DeepCopy()).Build())
		p := NewProviderWithConfig(nil)
		_, err := p.fetchRepoChart(context.Background(), &ChartSourceParams{
			Source: "app", RepoURL: repo.URL, Version: "1.0.0",
			Auth: &AuthParams{SecretRef: &SecretRefParams{Name: "creds"}},
		}, "team-a", "team-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(leaked.Load()).To(BeFalse(), "the Authorization header went to another host")
	})

	It("still sends them to a download URL on the repository's own origin", func() {
		var got atomic.Value
		var repoURL string
		repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/index.yaml" {
				_, _ = w.Write([]byte(index(repoURL + "/charts/app-1.0.0.tgz")))
				return
			}
			got.Store(r.Header.Get("Authorization"))
			_, _ = w.Write(createMinimalChartArchive("app", "1.0.0"))
		}))
		defer repo.Close()
		repoURL = repo.URL

		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(creds.DeepCopy()).Build())
		p := NewProviderWithConfig(nil)
		_, err := p.fetchRepoChart(context.Background(), &ChartSourceParams{
			Source: "app", RepoURL: repo.URL, Version: "1.0.0",
			Auth: &AuthParams{SecretRef: &SecretRefParams{Name: "creds"}},
		}, "team-a", "team-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Load()).NotTo(BeEmpty())
	})

	It("resolves registry credentials once per fetch, so the cache key and the download agree", func() {
		var authorized atomic.Int32
		var repoURL string
		repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := r.BasicAuth(); !ok {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			authorized.Add(1)
			if r.URL.Path == "/index.yaml" {
				_, _ = w.Write([]byte(index(repoURL + "/app-1.0.0.tgz")))
				return
			}
			_, _ = w.Write(createMinimalChartArchive("app", "1.0.0"))
		}))
		defer repo.Close()
		repoURL = repo.URL

		raw, err := json.Marshal(helmregistry.Registry{Name: "cm", URL: repo.URL, Secret: "helm-registry-cm", Namespaces: []string{"team-a"}})
		Expect(err).NotTo(HaveOccurred())
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: helmregistry.ConfigMapName},
			Data:       map[string]string{"cm": string(raw)},
		}
		secret := creds.DeepCopy()
		secret.Namespace, secret.Name = types.DefaultKubeVelaNS, "helm-registry-cm"
		// The first read of the registries fails, every later one succeeds:
		// the cache key is built without credentials, so the download must
		// not use them either.
		var reads atomic.Int32
		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm, secret).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*corev1.ConfigMap); ok && reads.Add(1) == 1 {
					return errors.New("api server unreachable")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build())

		p := NewProviderWithConfig(nil)
		shared := &RenderOptionsParams{Cache: &CacheParams{Key: "shared"}}
		params := &ChartSourceParams{Source: "app", RepoURL: repo.URL, Version: "1.0.0"}
		_, err = p.fetchChart(context.Background(), params, shared, "team-a", "team-a")
		Expect(err).To(HaveOccurred(), "the pull is anonymous, as its cache key says")
		Expect(authorized.Load()).To(BeZero())

		By("An out-of-scope namespace sharing the cache key gets nothing cached for it")
		_, err = p.fetchChart(context.Background(), params, shared, "team-b", "team-b")
		Expect(err).To(HaveOccurred())
		Expect(authorized.Load()).To(BeZero())
	})
})

var _ = Describe("credential redaction", func() {
	It("strips userinfo, query and fragment from a URL for logs", func() {
		Expect(redactURL("https://ci:s3cret@charts.example.com/a/b?token=x#f")).To(Equal("https://charts.example.com/a/b"))
		Expect(redactURL("oci://acme.jfrog.io/helm/app")).To(Equal("oci://acme.jfrog.io/helm/app"))
		Expect(redactURL("::not a url")).To(Equal("<unparsable URL>"))
		// An opaque URL keeps its userinfo in Opaque, which clearing User does not touch.
		Expect(redactURL("https:ci:s3cret@charts.example.com/a")).NotTo(ContainSubstring("s3cret"))
		Expect(redactURL("https:/ci:s3cret@charts.example.com/a")).NotTo(ContainSubstring("s3cret"))
		Expect(redactURL("https:/ci%3As3cret%40charts.example.com/a")).NotTo(ContainSubstring("s3cret"))
	})

	It("strips URL credentials and token-like query values from free text", func() {
		out := redactCredentials(`failed: Get "https://ci:s3cret@h/x?access_token=abc&sig=def&page=2"`)
		Expect(out).NotTo(ContainSubstring("s3cret"))
		Expect(out).NotTo(ContainSubstring("abc"))
		Expect(out).NotTo(ContainSubstring("def"))
		Expect(out).To(ContainSubstring("page=2"))
	})
})

var _ = Describe("chart downloads stay on the repository's scheme", func() {
	It("refuses an http chart URL listed by an https repository before requesting it", func() {
		var requested atomic.Bool
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requested.Store(true)
			_, _ = w.Write(createMinimalChartArchive("app", "1.0.0"))
		}))
		defer plain.Close()
		repo := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  app:\n    - name: app\n      version: 1.0.0\n      urls:\n        - " + plain.URL + "/app-1.0.0.tgz\n"))
		}))
		defer repo.Close()

		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		orig := singleton.KubeClient.Get()
		DeferCleanup(func() { singleton.KubeClient.Set(orig) })
		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: "team-a"},
			Type:       corev1.SecretTypeOpaque,
			Data:       map[string][]byte{"username": []byte("ci"), "password": []byte("s3cret"), "insecureSkipTLS": []byte("true")},
		}).Build())

		p := NewProviderWithConfig(nil)
		_, err := p.fetchRepoChart(context.Background(), &ChartSourceParams{
			Source: "app", RepoURL: repo.URL, Version: "1.0.0",
			Auth: &AuthParams{SecretRef: &SecretRefParams{Name: "creds"}},
		}, "team-a", "team-a")
		Expect(err).To(MatchError(ContainSubstring("plain http")))
		Expect(requested.Load()).To(BeFalse(), "the http chart URL was requested")
	})

	It("strips the client identity, not the trust settings, for another origin", func() {
		opts := withoutIdentity(&common.HTTPOption{Username: "u", Password: "p", BearerToken: "t", CertFile: "c", KeyFile: "k", CaFile: "ca", InsecureSkipTLS: true})
		Expect(opts.Username + opts.Password + opts.BearerToken + opts.CertFile + opts.KeyFile).To(BeEmpty())
		Expect(opts.CaFile).To(Equal("ca"))
		Expect(opts.InsecureSkipTLS).To(BeTrue())
	})
})
