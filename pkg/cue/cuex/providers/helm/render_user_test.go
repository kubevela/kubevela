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
	"time"

	"github.com/kubevela/pkg/cue/cuex/providers"
	"github.com/kubevela/pkg/util/singleton"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/kubernetes"
	clientsetfake "k8s.io/client-go/kubernetes/fake"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// A real install acts as the user the controller recorded for the Application, never as one
// looked up from the names in the template's $params.context.
var _ = Describe("Render acts as the Application's recorded user", func() {
	var (
		users   []string
		called  bool
		restore func()
	)

	app := func(name, ns, username string) *v1beta1.Application {
		return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns,
			Annotations: map[string]string{oam.AnnotationApplicationUsername: username},
		}}
	}
	controllerCtx := func(a *v1beta1.Application) context.Context {
		return auth.WithApplicationIdentity(context.Background(), a)
	}

	BeforeEach(func() {
		users, called = nil, false
		scheme := runtime.NewScheme()
		Expect(v1beta1.AddToScheme(scheme)).To(Succeed())
		origKube := singleton.KubeClient.Get()
		// The cluster's copy of shop names root: a render that looked the Application up by
		// name would act as root.
		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(app("shop", "team-a", "root")).Build())

		p := NewProvider()
		saveConfig, saveClient := p.actionConfigFactory, p.kubeClientFactory
		cfg := fakeActionConfig()
		cs := clientsetfake.NewSimpleClientset()
		p.actionConfigFactory = func(ctx context.Context, _ string) (*action.Configuration, error) {
			called = true
			if u, ok := request.UserFrom(ctx); ok && u != nil {
				users = append(users, u.GetName())
			} else {
				users = append(users, "")
			}
			return cfg, nil
		}
		p.kubeClientFactory = func(context.Context) (kubernetes.Interface, error) { return cs, nil }
		p.cache.Put("repo/"+sourceCacheID("user-chart")+"/1.0.0", createChartArchive(&chart.Chart{
			Metadata:  &chart.Metadata{Name: "user-chart", Version: "1.0.0"},
			Templates: []*chart.File{{Name: "templates/cm.yaml", Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-cm\n")}},
		}), time.Hour)
		restore = func() {
			p.actionConfigFactory, p.kubeClientFactory = saveConfig, saveClient
			singleton.KubeClient.Set(origKube)
		}
	})
	AfterEach(func() { restore() })

	render := func(ctx context.Context, c *ContextParams) error {
		_, err := Render(ctx, &providers.Params[RenderParams]{Params: RenderParams{
			Chart:   ChartSourceParams{Source: "user-chart", Version: "1.0.0"},
			Release: &ReleaseParams{Name: "rel", Namespace: "team-a"},
			Context: c,
		}})
		return err
	}

	It("acts as the user the controller recorded, not one looked up by the template's names", func() {
		err := render(controllerCtx(app("shop", "team-a", "alice")),
			&ContextParams{AppName: "shop", AppNamespace: "team-a", Name: "web", Namespace: "team-a"})
		Expect(err).NotTo(HaveOccurred())
		Expect(users).NotTo(BeEmpty())
		Expect(users).To(HaveEach("alice"))
	})

	It("acts as the recorded user when the template names no Application", func() {
		err := render(controllerCtx(app("shop", "team-a", "alice")), &ContextParams{Name: "web", Namespace: "team-a"})
		Expect(err).NotTo(HaveOccurred())
		Expect(users).To(HaveEach("alice"))
	})

	It("installs nothing under AuthenticateApplication when no Application user was recorded", func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
		err := render(context.Background(), &ContextParams{AppName: "shop", AppNamespace: "team-a", Name: "web", Namespace: "team-a"})
		Expect(err).To(MatchError(ContainSubstring("no Application identity")))
		Expect(called).To(BeFalse())
	})

	It("reads the Application's publishVersion as the controller, not as its user", func() {
		pinned := app("shop", "team-a", "root")
		pinned.Annotations[oam.AnnotationPublishVersion] = "v1"
		base := fake.NewClientBuilder().WithScheme(singleton.KubeClient.Get().Scheme()).WithObjects(pinned).Build()
		// alice may create shop but not get it
		singleton.KubeClient.Set(interceptor.NewClient(base, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if u, ok := request.UserFrom(ctx); ok && u != nil && u.GetName() != "" {
					return apierrors.NewForbidden(v1beta1.SchemeGroupVersion.WithResource("applications").GroupResource(), key.Name, nil)
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}))
		vctx := &ContextParams{AppName: "shop", AppNamespace: "team-a", Name: "web", Namespace: "team-a"}
		Expect(render(request.WithUser(controllerCtx(app("shop", "team-a", "alice")), nil), vctx)).To(Succeed())
		Expect(vctx.PublishVersion).To(Equal("v1"))
		Expect(users).To(HaveEach("alice"))
	})
})
