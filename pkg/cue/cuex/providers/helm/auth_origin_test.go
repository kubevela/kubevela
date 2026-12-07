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

	creds := func(extra map[string][]byte) *corev1.Secret {
		data := map[string][]byte{"username": []byte("ci"), "password": []byte("s3cret")}
		for k, v := range extra {
			data[k] = v
		}
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: "team-a"},
			Type:       corev1.SecretTypeOpaque,
			Data:       data,
		}
	}
	index := func(downloadURL string) string {
		return "apiVersion: v1\nentries:\n  app:\n    - name: app\n      version: 1.0.0\n      urls:\n        - " + downloadURL + "\n"
	}
	fetch := func(repoURL string) error {
		_, err := NewProviderWithConfig(nil).fetchRepoChart(context.Background(), &ChartSourceParams{
			Source: "app", RepoURL: repoURL, Version: "1.0.0",
			Auth: &AuthParams{SecretRef: &SecretRefParams{Name: "creds"}},
		}, "team-a", "team-a")
		return err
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

		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(creds(nil)).Build())
		Expect(fetch(repo.URL)).To(Succeed())
		Expect(leaked.Load()).To(BeFalse(), "the Authorization header went to another host")
	})

	It("still sends them to a download URL on the repository's own origin", func() {
		var got atomic.Value
		got.Store("")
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

		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(creds(nil)).Build())
		Expect(fetch(repo.URL)).To(Succeed())
		Expect(got.Load()).NotTo(BeEmpty())
	})

	It("refuses an http chart URL listed by an https repository before requesting it", func() {
		var requested atomic.Bool
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requested.Store(true)
			_, _ = w.Write(createMinimalChartArchive("app", "1.0.0"))
		}))
		defer plain.Close()
		repo := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(index(plain.URL + "/app-1.0.0.tgz")))
		}))
		defer repo.Close()

		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(creds(map[string][]byte{"insecureSkipTLS": []byte("true")})).Build())
		Expect(fetch(repo.URL)).To(MatchError(ContainSubstring("plain http")))
		Expect(requested.Load()).To(BeFalse(), "the http chart URL was requested")
	})

	It("strips the client identity, not the trust settings, for another origin", func() {
		opts := withoutIdentity(&common.HTTPOption{Username: "u", Password: "p", BearerToken: "t", CertFile: "c", KeyFile: "k", CaFile: "ca", InsecureSkipTLS: true})
		Expect(opts.Username + opts.Password + opts.BearerToken + opts.CertFile + opts.KeyFile).To(BeEmpty())
		Expect(opts.CaFile).To(Equal("ca"))
		Expect(opts.InsecureSkipTLS).To(BeTrue())
	})
})

var _ = Describe("credential redaction", func() {
	It("strips userinfo, query and fragment from a URL, an opaque one included", func() {
		Expect(redactURL("https://ci:s3cret@charts.example.com/a/b?token=x#f")).To(Equal("https://charts.example.com/a/b"))
		Expect(redactURL("::not a url")).To(Equal("<unparsable URL>"))
		Expect(redactURL("https:ci:s3cret@charts.example.com/a")).NotTo(ContainSubstring("s3cret"))
		Expect(redactURL("https:/ci:s3cret@charts.example.com/a")).NotTo(ContainSubstring("s3cret"))
		Expect(redactURL("https:/ci%3As3cret%40charts.example.com/a")).NotTo(ContainSubstring("s3cret"))
	})
})
