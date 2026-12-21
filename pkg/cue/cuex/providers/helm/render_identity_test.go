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

	"github.com/kubevela/pkg/cue/cuex/providers"
	"github.com/kubevela/pkg/util/singleton"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
)

// The Application a render acts for, and the namespace it may read from, come from what the
// controller recorded on the Go context, never from the template's $params.context.
var _ = Describe("Render takes the Application from the controller, not the template", func() {
	var called bool
	var restore func()

	controllerCtx := func() context.Context {
		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}}
		return auth.WithApplicationIdentity(context.Background(), app)
	}

	BeforeEach(func() {
		called = false
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		origKube := singleton.KubeClient.Get()
		singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "registry-creds", Namespace: "vela-system"},
			Type:       corev1.SecretTypeBasicAuth,
			Data:       map[string][]byte{"username": []byte("admin"), "password": []byte("hunter2")},
		}).Build())
		p := NewProvider()
		saveConfig := p.actionConfigFactory
		p.actionConfigFactory = func(context.Context, string) (*action.Configuration, error) {
			called = true
			return fakeActionConfig(), nil
		}
		restore = func() {
			p.actionConfigFactory = saveConfig
			singleton.KubeClient.Set(origKube)
		}
	})
	AfterEach(func() { restore() })

	render := func(ctx context.Context, c *ContextParams, auth *AuthParams) error {
		_, err := Render(ctx, &providers.Params[RenderParams]{Params: RenderParams{
			Chart:   ChartSourceParams{Source: "https://charts.example/c-1.0.0.tgz", Auth: auth},
			Release: &ReleaseParams{Name: "rel", Namespace: "team-a"},
			Context: c,
		}})
		return err
	}

	It("refuses a template that names another Application", func() {
		err := render(controllerCtx(), &ContextParams{AppName: "admin-app", AppNamespace: "team-a", Name: "web"}, nil)
		Expect(err).To(MatchError(ContainSubstring(`names Application "admin-app" but runs for "shop"`)))
		Expect(called).To(BeFalse(), "nothing is installed")
	})

	It("refuses a template that names another namespace, at admission too", func() {
		for _, ctx := range []context.Context{controllerCtx(), WithDryRun(controllerCtx())} {
			err := render(ctx, &ContextParams{AppName: "admin-app", AppNamespace: "vela-system", Name: "web"},
				&AuthParams{SecretRef: &SecretRefParams{Name: "registry-creds", Namespace: "vela-system"}})
			Expect(err).To(MatchError(ContainSubstring(`names namespace "vela-system" but runs for an Application in "team-a"`)))
		}
		Expect(called).To(BeFalse(), "nothing is installed")
	})

	It("reads Secrets only from the recorded namespace when the template names none", func() {
		err := render(WithDryRun(controllerCtx()), &ContextParams{Name: "web"},
			&AuthParams{SecretRef: &SecretRefParams{Name: "registry-creds", Namespace: "vela-system"}})
		Expect(err).To(MatchError(ContainSubstring(`MUST be in the Application namespace "team-a"`)))
	})

	It("writes the recorded Application into the context", func() {
		c := &ContextParams{Name: "web"}
		app, err := renderApplication(controllerCtx(), c)
		Expect(err).NotTo(HaveOccurred())
		Expect(app).To(Equal(renderApp{name: "shop", namespace: "team-a"}))
		Expect(c.AppName).To(Equal("shop"))
		Expect(c.AppNamespace).To(Equal("team-a"))
	})
})
