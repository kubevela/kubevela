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
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	"github.com/kubevela/pkg/cue/cuex/providers"
	"github.com/kubevela/pkg/util/singleton"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/kubernetes"
	clientsetfake "k8s.io/client-go/kubernetes/fake"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Under AuthenticateApplication the Secrets and ConfigMaps a render reads for an Application
// are the ones its user may read: the controller's own rights do not stand in for theirs.
var _ = Describe("Render reads Secrets as the Application's user may", func() {
	var (
		mayRead  map[string]bool // object name -> alice may get it
		reviews  atomic.Int32
		authSeen atomic.Value
		hits     atomic.Int32
		repo     *httptest.Server
		restore  func()
		relCfg   *action.Configuration
	)

	BeforeEach(func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
		// Applications run as the user they record (authentication.withUser).
		withUser := auth.AuthenticationWithUser
		auth.AuthenticationWithUser = true
		DeferCleanup(func() { auth.AuthenticationWithUser = withUser })
		mayRead = map[string]bool{}
		reviews.Store(0)
		hits.Store(0)
		authSeen.Store("")
		var repoURL string
		repo = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if a := r.Header.Get("Authorization"); a != "" {
				authSeen.Store(a)
			}
			if r.URL.Path == "/index.yaml" {
				_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  app:\n    - name: app\n      version: 1.0.0\n      urls:\n        - " + repoURL + "/app-1.0.0.tgz\n"))
				return
			}
			_, _ = w.Write(createMinimalChartArchive("app", "1.0.0"))
		}))
		repoURL = repo.URL

		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(authorizationv1.AddToScheme(scheme)).To(Succeed())
		base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "registry-creds", Namespace: "team-a"},
				Type:       corev1.SecretTypeBasicAuth,
				Data:       map[string][]byte{"username": []byte("ci"), "password": []byte("s3cret")},
			},
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "db-values", Namespace: "team-a"},
				Data:       map[string][]byte{"values.yaml": []byte("password: hunter2\n")},
			},
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "app-values", Namespace: "team-a"},
				Data:       map[string]string{"values.yaml": "replicas: 2\n"},
			},
		).Build()
		origKube := singleton.KubeClient.Get()
		singleton.KubeClient.Set(interceptor.NewClient(base, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				review, ok := obj.(*authorizationv1.SubjectAccessReview)
				if !ok {
					return c.Create(ctx, obj, opts...)
				}
				reviews.Add(1)
				if review.Spec.User != "alice" || review.Spec.ResourceAttributes.Namespace != "team-a" {
					return errors.New("unexpected review")
				}
				review.Status.Allowed = mayRead[review.Spec.ResourceAttributes.Name]
				return nil
			},
		}))

		p := NewProvider()
		saveConfig, saveClient := p.actionConfigFactory, p.kubeClientFactory
		relCfg = fakeActionConfig()
		cs := clientsetfake.NewSimpleClientset()
		p.actionConfigFactory = func(context.Context, string) (*action.Configuration, error) { return relCfg, nil }
		p.kubeClientFactory = func(context.Context) (kubernetes.Interface, error) { return cs, nil }
		p.cache.Put("repo/"+sourceCacheID("values-chart")+"/1.0.0", createChartArchive(&chart.Chart{
			Metadata:  &chart.Metadata{Name: "values-chart", Version: "1.0.0", APIVersion: chart.APIVersionV2},
			Templates: []*chart.File{{Name: "templates/cm.yaml", Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-cm\n")}},
		}), time.Hour)
		restore = func() {
			repo.Close()
			p.actionConfigFactory, p.kubeClientFactory = saveConfig, saveClient
			singleton.KubeClient.Set(origKube)
		}
	})
	AfterEach(func() { restore() })

	alice := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "shop", Namespace: "team-a",
		Annotations: map[string]string{oam.AnnotationApplicationUsername: "alice"},
	}}
	appCtx := func() context.Context {
		return auth.WithApplicationIdentity(velaconfig.WithConsumerNamespace(context.Background(), "team-a"), alice)
	}
	renderChartAuth := func(ctx context.Context) error {
		_, err := Render(ctx, &providers.Params[RenderParams]{Params: RenderParams{
			Chart: ChartSourceParams{Source: "app", RepoURL: repo.URL, Version: "1.0.0",
				Auth: &AuthParams{SecretRef: &SecretRefParams{Name: "registry-creds"}}},
			Release: &ReleaseParams{Name: "rel", Namespace: "team-a"},
			Context: &ContextParams{Name: "web"},
		}})
		return err
	}
	renderValuesFrom := func(kind, name string) error {
		_, err := Render(appCtx(), &providers.Params[RenderParams]{Params: RenderParams{
			Chart:      ChartSourceParams{Source: "values-chart", Version: "1.0.0"},
			Release:    &ReleaseParams{Name: "rel", Namespace: "team-a"},
			Context:    &ContextParams{Name: "web"},
			ValuesFrom: []ValuesFromParams{{Kind: kind, Name: name}},
		}})
		return err
	}

	It("refuses chart credentials the user may not read at admission, sending nothing", func() {
		err := renderChartAuth(WithDryRun(appCtx()))
		Expect(containsForbidden(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).NotTo(ContainSubstring("s3cret"))
		Expect(authSeen.Load()).To(Equal(""), "the chart host saw credentials")
		Expect(hits.Load()).To(BeZero(), "no chart request goes out")
	})

	It("refuses chart credentials the user may not read at reconcile", func() {
		err := renderChartAuth(appCtx())
		Expect(containsForbidden(err)).To(BeTrue(), "got %v", err)
		Expect(authSeen.Load()).To(Equal(""))
	})

	It("uses chart credentials the user may read", func() {
		mayRead["registry-creds"] = true
		Expect(renderChartAuth(WithDryRun(appCtx()))).To(Succeed())
		Expect(authSeen.Load()).NotTo(Equal(""), "the credentials reach the repository")
		Expect(reviews.Load()).To(BeNumerically(">", 0))
	})

	It("refuses a valuesFrom Secret or ConfigMap the user may not read", func() {
		err := renderValuesFrom("Secret", "db-values")
		Expect(containsForbidden(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).NotTo(ContainSubstring("hunter2"))

		err = renderValuesFrom("ConfigMap", "app-values")
		Expect(containsForbidden(err)).To(BeTrue(), "got %v", err)
	})

	It("merges a valuesFrom Secret the user may read", func() {
		mayRead["db-values"] = true
		Expect(renderValuesFrom("Secret", "db-values")).To(Succeed())
		rel, err := relCfg.Releases.Last("rel")
		Expect(err).NotTo(HaveOccurred())
		Expect(rel.Config).To(HaveKeyWithValue("password", "hunter2"), "the Secret's values reach the release")
	})
})

func containsForbidden(err error) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if apierrors.IsForbidden(e) {
			return true
		}
	}
	return false
}
