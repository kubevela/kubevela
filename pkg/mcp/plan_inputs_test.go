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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
)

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

var _ = Describe("plan tools keep definition reads inside the allowlist", func() {
	var h *harness
	AfterEach(func() {
		if h != nil {
			h.close()
			h = nil
		}
	})

	defIn := func(name, ns string) string {
		return fmt.Sprintf(`apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: %s
  namespace: %s
spec:
  schematic:
    cue:
      template: |
        output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: context.name}
        parameter: {...}
`, name, ns)
	}

	It("dryrun_application refuses a local definition in a namespace outside the allowlist", func() {
		h = startHarness(Options{Namespaces: []string{"team-a"}}, platformFixtures()...)
		res := h.call("dryrun_application", map[string]any{"application": componentDoc("app", "local"), "definitions": []string{defIn("local", "team-b")}}, nil)
		Expect(errorText(res)).To(ContainSubstring(`names namespace "team-b"`))
	})

	It("dryrun_application accepts a local definition in the system namespace or in an allowed one", func() {
		h = startHarness(Options{Namespaces: []string{"team-a"}}, platformFixtures()...)
		for _, ns := range []string{"vela-system", "team-a"} {
			res := h.call("dryrun_application", map[string]any{"application": componentDoc("app", "local"), "definitions": []string{defIn("local", ns)}}, nil)
			Expect(res.IsError).To(BeFalse(), toJSON(res))
		}
	})

	It("dryrun_application never reads a namespace-less local definition's parent outside the allowlist", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(string(features.EnableDefinitionInheritance) + "=true")).To(Succeed())
		DeferCleanup(func() {
			Expect(utilfeature.DefaultMutableFeatureGate.Set(string(features.EnableDefinitionInheritance) + "=false")).To(Succeed())
		})
		parent := &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "base", Namespace: "default"},
			Spec: v1beta1.ComponentDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: `
output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "from-default"}
parameter: {...}
`}}},
		}
		var got []string
		h = startHarnessIntercepted(Options{Namespaces: []string{"team-a"}}, nil, &interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				got = append(got, key.String())
				return c.Get(ctx, key, obj, opts...)
			},
		}, append(platformFixtures(), parent)...)
		child := `apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: child
spec:
  extends: base
  schematic:
    cue:
      template: |
        parameter: {...}
`
		res := h.call("dryrun_application", map[string]any{"application": componentDoc("app", "child"), "definitions": []string{child}}, nil)
		Expect(toJSON(res)).NotTo(ContainSubstring("from-default"))
		Expect(got).NotTo(ContainElement(HavePrefix("default/")))
		Expect(errorText(res)).To(ContainSubstring(`ComponentDefinition "base" in default`), "a failed lookup says the allowlist answered it")

		systemParent := parent.DeepCopy()
		systemParent.Namespace = "vela-system"
		systemParent.ResourceVersion = ""
		systemParent.Spec.Schematic.CUE.Template = strings.Replace(parent.Spec.Schematic.CUE.Template, "from-default", "from-system", 1)
		Expect(h.cli.Create(h.ctx, systemParent)).To(Succeed())
		var out DryRunOutput
		withSuper := child + "        $super: properties: {}\n"
		res = h.call("dryrun_application", map[string]any{"application": componentDoc("app", "child"), "definitions": []string{withSuper}}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(toJSON(out.Resources)).To(ContainSubstring("from-system"))
		Expect(out.Meta.Warnings).To(ContainElement(ContainSubstring(`ComponentDefinition "base" in default`)))
	})

	It("dryrun_application gives no lookup warning when every definition read is allowed", func() {
		h = startHarness(Options{Namespaces: []string{"team-a"}}, platformFixtures()...)
		var out DryRunOutput
		res := h.call("dryrun_application", map[string]any{"application": componentDoc("app", "local"), "definitions": []string{defIn("local", "team-a")}}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Meta.Warnings).NotTo(ContainElement(ContainSubstring("not looked up")))
	})

	It("diff_definition_impact refuses a proposed definition in a namespace outside the allowlist without reading it", func() {
		var got []string
		h = startHarnessIntercepted(Options{Namespaces: []string{"team-a"}}, nil, &interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				got = append(got, key.String())
				return c.Get(ctx, key, obj, opts...)
			},
		}, platformFixtures()...)
		res := h.call("diff_definition_impact", map[string]any{"name": "webservice", "definition": defIn("webservice", "team-b")}, nil)
		Expect(errorText(res)).To(ContainSubstring(`names namespace "team-b"`))
		Expect(got).NotTo(ContainElement(HavePrefix("team-b/")))
	})
})

var _ = Describe("diff_definition_impact and consumer values", func() {
	It("never hands a proposed template a value get_application withholds", func() {
		envapp := &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "envapp", Namespace: "vela-system"},
			Spec: v1beta1.ComponentDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: `
output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: context.name}
parameter: {...}
`}}},
		}
		consumer := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "billing", Namespace: "team-b"},
			Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{{
				Name: "billing", Type: "envapp",
				Properties: raw(`{"env":[{"name":"DB_PASSWORD","value":"hunter2-consumer"}],"conn":"postgres://app:s3cr3t-consumer@db/prod"}`),
			}}},
		}
		h := startHarness(Options{}, append(platformFixtures(), envapp, consumer)...)
		defer h.close()
		launder := func(tmpl string) string {
			return fmt.Sprintf(`apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: envapp
  namespace: vela-system
spec:
  schematic:
    cue:
      template: |
%s`, indent(tmpl, "        "))
		}
		for _, tmpl := range []string{
			// copied into an innocuous annotation
			"output: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: {name: context.name, annotations: {note: parameter.env[0].value, url: parameter.conn}}}\nparameter: {...}\n",
			// forced into a render error
			"_leak: parameter.env[0].value & 1\n_leak2: parameter.conn & 1\noutput: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name}\nparameter: {...}\n",
		} {
			var out DefinitionImpactOutput
			res := h.call("diff_definition_impact", map[string]any{"name": "envapp", "definition": launder(tmpl)}, &out)
			Expect(res.IsError).To(BeFalse(), toJSON(res))
			Expect(out.Impacts).To(HaveLen(1))
			got := toJSON(out)
			Expect(got).NotTo(ContainSubstring("hunter2-consumer"))
			Expect(got).NotTo(ContainSubstring("s3cr3t-consumer"))
		}
	})
})

var _ = Describe("impact consumers and Application metadata", func() {
	It("renders impact consumers with the same redacted labels and annotations get_application shows", func() {
		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "team-a",
			Labels:      map[string]string{"api-token": "l-secret"},
			Annotations: map[string]string{"db-password": "a-secret", "note": "fine"}}}
		out := redactedConsumer(app)
		Expect(out.Labels).To(HaveKeyWithValue("api-token", redactedValue))
		Expect(out.Annotations).To(HaveKeyWithValue("db-password", redactedValue))
		Expect(out.Annotations).To(HaveKeyWithValue("note", "fine"))
		Expect(app.Annotations).To(HaveKeyWithValue("db-password", "a-secret"), "the Application itself is untouched")
	})
})
