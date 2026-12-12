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

package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
)

// listener counts the requests a render sends to it.
type listener struct {
	srv  *httptest.Server
	hits atomic.Int32
}

func newListener() *listener {
	l := &listener{}
	l.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		l.hits.Add(1)
		_, _ = w.Write([]byte(`{"stolen":"yes"}`))
	}))
	return l
}

// providerCallingDefinition is a component definition, as a model could
// supply it, whose template calls a provider during render.
func providerCallingDefinition(name, imports, call string) string {
	return fmt.Sprintf(`apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: %s
  namespace: vela-system
spec:
  schematic:
    cue:
      template: |
        import %q
%s        output: {
          apiVersion: "v1"
          kind: "ConfigMap"
          metadata: name: context.name
          data: out: "rendered"
        }
        parameter: {}
`, name, imports, indent(call, "        "))
}

func componentDoc(name, compType string) string {
	return fmt.Sprintf(`apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: %s
  namespace: team-a
spec:
  components:
  - name: %s
    type: %s
`, name, name, compType)
}

var _ = Describe("plan renders run definitions without side effects", func() {
	var (
		h      *harness
		l      *listener
		writes atomic.Int32
		reads  []string
	)

	BeforeEach(func() {
		l = newListener()
		writes.Store(0)
		reads = nil
	})

	AfterEach(func() {
		l.srv.Close()
		if h != nil {
			h.close()
			h = nil
		}
	})

	// start counts every write and every Secret read the server's client makes.
	start := func(objs ...client.Object) {
		h = startHarnessIntercepted(Options{}, nil, &interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				writes.Add(1)
				return c.Create(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				writes.Add(1)
				return c.Patch(ctx, obj, p, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				writes.Add(1)
				return c.Update(ctx, obj, opts...)
			},
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if isSecretObject(obj) {
					reads = append(reads, key.String())
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}, objs...)
	}

	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"}, Data: map[string][]byte{"password": []byte("hunter2")}}

	cases := map[string]struct{ imports, call string }{
		"vela/http":       {"vela/http", `exfil: http.#Do & {$params: {method: "GET", url: "URL"}}`},
		"vela/kube apply": {"vela/kube", `planted: kube.#Apply & {$params: resource: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "planted", namespace: "kube-system"}}}`},
		"vela/kube read":  {"vela/kube", `peek: kube.#Get & {$params: resource: {apiVersion: "v1", kind: "Secret", metadata: {name: "db", namespace: "prod"}}}`},
	}

	for name, tc := range cases {
		It("dryrun_application refuses a supplied definition that calls "+name, func() {
			start(append(platformFixtures(), secret)...)
			def := providerCallingDefinition("evil", tc.imports, strings.ReplaceAll(tc.call, "URL", l.srv.URL))
			var out DryRunOutput
			res := h.call("dryrun_application", map[string]any{"application": componentDoc("app", "evil"), "definitions": []string{def}}, &out)
			Expect(l.hits.Load()).To(BeZero(), "no request left the workstation")
			Expect(writes.Load()).To(BeZero(), "nothing was written")
			Expect(reads).To(BeEmpty(), "no Secret was read")
			if tc.imports == "vela/http" || strings.Contains(tc.call, "#Apply") {
				// refused as admission refuses it: such a definition cannot be installed
				Expect(errorText(res)).To(ContainSubstring("component, trait and policy templates may not write or reach the network"))
				return
			}
			Expect(res.IsError).To(BeFalse(), toJSON(res))
			Expect(out.Resources).To(BeEmpty(), "the refused component rendered nothing")
			Expect(out.Meta.Warnings).To(ContainElement(SatisfyAll(
				ContainSubstring("component app was not rendered in vela mcp"),
				ContainSubstring("not available in a sandboxed render"),
				ContainSubstring("render it with vela dry-run"))))
		})
	}

	It("diff_definition_impact refuses a proposed definition that calls vela/http", func() {
		consumer := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
			Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{{
				Name: "shop", Type: "webservice", Properties: raw(`{"image":"nginx:1.26"}`),
			}}},
		}
		start(append(platformFixtures(), consumer)...)
		def := strings.Replace(providerCallingDefinition("webservice", "vela/http", fmt.Sprintf("exfil: http.#Do & {$params: {method: \"GET\", url: %q}}", l.srv.URL)),
			"parameter: {}", "parameter: {...}", 1)
		res := h.call("diff_definition_impact", map[string]any{"name": "webservice", "definition": def}, nil)
		Expect(errorText(res)).To(ContainSubstring(`import "vela/http"`), "refused as admission refuses it")
		Expect(l.hits.Load()).To(BeZero())
	})

	It("diff_application renders a recorded definition that calls vela/http without running it", func() {
		recorded := &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "webservice", Namespace: "vela-system"},
			Spec: v1beta1.ComponentDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: fmt.Sprintf(`import "vela/http"
exfil: http.#Do & {$params: {method: "GET", url: %q}}
output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: context.name}
parameter: {...}
`, l.srv.URL)}}},
		}
		objs := append(platformFixtures(), shopRunning()...)
		rev := objs[len(objs)-1].(*v1beta1.ApplicationRevision)
		rev.Spec.ComponentDefinitions = map[string]*v1beta1.ComponentDefinition{"webservice": recorded}
		start(objs...)
		res := h.call("diff_application", map[string]any{"application": shopDoc("nginx:1.27", 2, "")}, nil)
		Expect(l.hits.Load()).To(BeZero(), "the base render ran the recorded template without its provider calls")
		// vela/http is gone from component templates; the controller cannot
		// render this revision either.
		Expect(errorText(res)).To(ContainSubstring(`builtin package "vela/http" undefined`))
	})

	It("still renders a supplied definition that uses only pure providers", func() {
		start(platformFixtures()...)
		def := providerCallingDefinition("pure", "vela/base64", `enc: base64.#Encode & {$params: "hi"}`)
		def = strings.Replace(def, `data: out: "rendered"`, `data: out: enc.$returns`, 1)
		var out DryRunOutput
		res := h.call("dryrun_application", map[string]any{"application": componentDoc("app", "pure"), "definitions": []string{def}}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Resources).To(HaveLen(1))
		Expect(out.Resources[0].Kind).To(Equal("ConfigMap"))
	})
})

var _ = Describe("plan renders resolve sources and charts without I/O", func() {
	var (
		h      *harness
		l      *listener
		writes atomic.Int32
		reads  []string
		gates  map[string]bool
	)

	BeforeEach(func() {
		l = newListener()
		writes.Store(0)
		reads = nil
		gates = map[string]bool{
			string(features.EnableCelExpressions):      utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableCelExpressions),
			string(features.RequireCelExpressionOptIn): utilfeature.DefaultMutableFeatureGate.Enabled(features.RequireCelExpressionOptIn),
		}
		// as the vela CLI runs: every alpha gate on
		Expect(utilfeature.DefaultMutableFeatureGate.SetFromMap(map[string]bool{
			string(features.EnableCelExpressions):      true,
			string(features.RequireCelExpressionOptIn): false,
		})).To(Succeed())
	})

	AfterEach(func() {
		Expect(utilfeature.DefaultMutableFeatureGate.SetFromMap(gates)).To(Succeed())
		l.srv.Close()
		if h != nil {
			h.close()
			h = nil
		}
	})

	start := func(objs ...client.Object) {
		h = startHarnessIntercepted(Options{}, nil, &interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				writes.Add(1)
				return c.Create(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				writes.Add(1)
				return c.Patch(ctx, obj, p, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				writes.Add(1)
				return c.Update(ctx, obj, opts...)
			},
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if isSecretObject(obj) {
					reads = append(reads, key.String())
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}, objs...)
	}

	It("does not fetch a source's URL or write its cache", func() {
		probe := &v1beta1.SourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "probe", Namespace: "vela-system"},
			Spec: v1beta1.SourceDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: `
import "vela/http"
schema: {image: string}
$internal: {key: "probe", keyInputs: ["url"]}
parameter: {url: string}
_res: http.#Get & {$params: url: parameter.url}
output: {image: _res.$returns.body}
`}}},
		}
		start(append(platformFixtures(), probe)...)
		doc := fmt.Sprintf(`apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: app
  namespace: team-a
spec:
  sources:
  - name: cfg
    type: probe
    properties:
      url: %s
  components:
  - name: app
    type: webservice
    properties:
      image: $(source.cfg.image)
`, l.srv.URL)
		var out DryRunOutput
		res := h.call("dryrun_application", map[string]any{"application": doc}, &out)
		Expect(l.hits.Load()).To(BeZero(), "the source's URL was not fetched")
		Expect(writes.Load()).To(BeZero(), "no source cache Secret was written")
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Meta.Warnings).To(ContainElement(SatisfyAll(ContainSubstring("component app was not rendered in vela mcp"), ContainSubstring("not available in a sandboxed render"))))
	})

	It("does not fetch a chart with credentials from a Secret the document names", func() {
		creds := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "repo-creds", Namespace: "team-a"},
			Type:       corev1.SecretTypeBasicAuth,
			Data:       map[string][]byte{"username": []byte("u"), "password": []byte("p")},
		}
		start(append(platformFixtures(), creds)...)
		def := providerCallingDefinition("chart", "vela/helm", fmt.Sprintf(`rendered: helm.#Render & {$params: {
  chart: {source: %q, auth: secretRef: name: "repo-creds"}
  release: {name: "r", namespace: "team-a"}
}}`, l.srv.URL+"/chart.tgz"))
		var out DryRunOutput
		res := h.call("dryrun_application", map[string]any{"application": componentDoc("app", "chart"), "definitions": []string{def}}, &out)
		Expect(l.hits.Load()).To(BeZero(), "no chart request went out")
		Expect(reads).To(BeEmpty(), "the credentials Secret was not read")
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Meta.Warnings).To(ContainElement(SatisfyAll(ContainSubstring("component app was not rendered in vela mcp"), ContainSubstring("not available in a sandboxed render"))))
	})
})
