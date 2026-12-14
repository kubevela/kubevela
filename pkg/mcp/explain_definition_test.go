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
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const exposeTemplate = `
outputs: service: {
	apiVersion: "v1"
	kind:       "Service"
	spec: {
		selector: "app.oam.dev/component": context.name
		ports: [for p in parameter.ports {port: p, targetPort: p}]
		type: parameter.type
	}
}
outputs: ingress: {
	apiVersion: "networking.k8s.io/v1"
	kind:       "Ingress"
	spec: rules: [{host: parameter["host"]}]
}
patch: metadata: annotations: "expose.oam.dev/type": parameter.type
parameter: {
	// +usage=Ports to expose
	ports: [...int]
	// +usage=Service type
	type: *"ClusterIP" | "NodePort" | "LoadBalancer"
	host?: string
}
`

func explainFixtures() []client.Object {
	objs := append(platformFixtures(), webApp(), failedApp())
	webservice := objs[1].(*v1beta1.ComponentDefinition)
	webservice.Spec.Workload = oamcommon.WorkloadTypeDescriptor{Type: "deployments.apps", Definition: oamcommon.WorkloadGVK{APIVersion: "apps/v1", Kind: "Deployment"}}
	webservice.Spec.Status = &oamcommon.Status{HealthPolicy: "isHealth: context.output.status.readyReplicas == context.output.spec.replicas"}
	webservice.Annotations[types.AnnoDefinitionAlias] = "Web Service"
	for i, rev := range []int64{3, 1, 2} {
		objs = append(objs, &v1beta1.DefinitionRevision{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "webservice-v" + string(rune('0'+rev)),
				Namespace:         types.DefaultKubeVelaNS,
				Labels:            map[string]string{oam.LabelComponentDefinitionName: "webservice"},
				CreationTimestamp: metav1.NewTime(time.Date(2026, 9, 1+i, 0, 0, 0, 0, time.UTC)),
			},
			Spec: v1beta1.DefinitionRevisionSpec{Revision: rev, RevisionHash: "hash" + string(rune('0'+rev)), DefinitionType: oamcommon.ComponentType},
		})
	}
	objs = append(objs, &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "expose", Namespace: types.DefaultKubeVelaNS, Labels: map[string]string{types.LabelDefinitionDeprecated: "true"}},
		Spec: v1beta1.TraitDefinitionSpec{
			AppliesToWorkloads:  []string{"deployments.apps", "statefulsets.apps"},
			AppliesToComponents: []string{"webservice", "kit/v1/bucket"},
			ConflictsWith:       []string{"gateway"},
			PodDisruptive:       false,
			Stage:               v1beta1.PostDispatch,
			Schematic:           &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: exposeTemplate}},
			Restrictions:        &oamcommon.DefinitionRestrictions{Namespaces: []string{"team-a"}},
		},
	})
	return objs
}

var _ = Describe("explain_definition", func() {
	var h *harness

	AfterEach(func() {
		if h != nil {
			h.close()
			h = nil
		}
	})

	It("explains a component definition with workload, health, revisions and consumers", func() {
		h = startHarness(Options{}, explainFixtures()...)
		var out ExplainDefinitionOutput
		res := h.call("explain_definition", map[string]any{"name": "webservice"}, &out)
		Expect(res.IsError).To(BeFalse())
		Expect(out.Type).To(Equal(DefinitionTypeComponent))
		Expect(out.Alias).To(Equal("Web Service"))
		Expect(out.Workload).To(Equal(&WorkloadInfo{Type: "deployments.apps", APIVersion: "apps/v1", Kind: "Deployment"}))
		Expect(out.Health.HealthPolicy).To(ContainSubstring("readyReplicas"))
		Expect(out.Produces).To(ConsistOf(ProducedResource{Path: "output", APIVersion: "apps/v1", Kind: "Deployment"}))
		Expect(out.ParameterUsage).To(ConsistOf(
			ParameterUsage{Parameter: "image", Fields: []string{"output.spec.template.spec.containers.image"}},
			ParameterUsage{Parameter: "port", Fields: []string{"output.spec.template.spec.containers.ports.containerPort"}},
		))
		Expect(out.Required).To(ConsistOf("image"))
		Expect(out.Revisions).To(HaveLen(3))
		Expect(out.Revisions[0].Revision).To(Equal(int64(3)))
		Expect(out.Revisions[2].Revision).To(Equal(int64(1)))
		Expect(out.Consumers.Count).To(Equal(1))
		Expect(out.Consumers.Applications).To(ConsistOf("team-a/web"))
		Expect(out.Consumers.NamespacesScanned).To(Equal([]string{"all"}))
		Expect(out.Evidence).To(ContainElement(ContainSubstring("ComponentDefinition vela-system/webservice")))
		Expect(out.InspectionError).To(BeEmpty())
	})

	It("reports a definition an addon upgrade deprecated", func() {
		objs := explainFixtures()
		objs[1].(*v1beta1.ComponentDefinition).Annotations[oam.AnnotationDefinitionDeprecatedBy] = oam.DeprecatedByAddon("kit", "1.1.0")
		h = startHarness(Options{}, objs...)
		var out ExplainDefinitionOutput
		h.call("explain_definition", map[string]any{"name": "webservice"}, &out)
		Expect(out.Deprecated).To(BeTrue())
	})

	It("explains a trait definition with behaviour, restrictions and multiple outputs", func() {
		h = startHarness(Options{Namespaces: []string{"team-b"}}, explainFixtures()...)
		var out ExplainDefinitionOutput
		h.call("explain_definition", map[string]any{"name": "expose", "type": "trait"}, &out)
		Expect(out.Deprecated).To(BeTrue())
		Expect(out.Trait.AppliesToWorkloads).To(ConsistOf("deployments.apps", "statefulsets.apps"))
		Expect(out.Trait.AppliesToComponents).To(ConsistOf("webservice", "kit/v1/bucket"))
		Expect(out.Trait.ConflictsWith).To(ConsistOf("gateway"))
		Expect(out.Trait.Stage).To(Equal("PostDispatch"))
		Expect(out.RestrictedToNamespaces).To(ConsistOf("team-a"))
		Expect(out.Produces).To(ConsistOf(
			ProducedResource{Path: "outputs.service", APIVersion: "v1", Kind: "Service"},
			ProducedResource{Path: "outputs.ingress", APIVersion: "networking.k8s.io/v1", Kind: "Ingress"},
			ProducedResource{Path: "patch", Kind: "(workload patch)"},
		))
		usage := map[string][]string{}
		for _, u := range out.ParameterUsage {
			usage[u.Parameter] = u.Fields
		}
		Expect(usage["ports"]).To(ConsistOf("outputs.service.spec.ports"))
		Expect(usage["type"]).To(ConsistOf("outputs.service.spec.type", "patch.metadata.annotations.expose.oam.dev/type"))
		Expect(usage["host"]).To(ConsistOf("outputs.ingress.spec.rules.host"))
		Expect(out.Required).To(ConsistOf("ports"))
		Expect(out.Revisions).To(BeEmpty())
		Expect(out.Consumers.Count).To(Equal(0), "team-b has no consumer of expose")
		Expect(out.Consumers.NamespacesScanned).To(Equal([]string{"team-b"}))
	})

	It("counts pinned references as consumers and reports restrictions on a component", func() {
		objs := explainFixtures()
		webservice := objs[1].(*v1beta1.ComponentDefinition)
		webservice.Spec.Restrictions = &oamcommon.DefinitionRestrictions{
			Namespaces:        []string{"team-*"},
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "apps"}},
		}
		pinned := webApp()
		pinned.Name = "pinned"
		pinned.Spec.Components[0].Type = "webservice@v2"
		h = startHarness(Options{}, append(objs, pinned)...)
		var out ExplainDefinitionOutput
		h.call("explain_definition", map[string]any{"name": "webservice", "type": "component"}, &out)
		Expect(out.Consumers.Applications).To(ContainElement("team-a/pinned"))
		Expect(out.RestrictedToNamespaces).To(Equal([]string{"team-*"}))
		Expect(out.RestrictedBySelector).To(Equal("tier=apps"))
	})

	It("explains an inherited definition with its metadata and a schema limitation, not an error", func() {
		child := &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "webservice-plus", Namespace: types.DefaultKubeVelaNS, Annotations: map[string]string{types.AnnoDefinitionDescription: "webservice with defaults"}},
			Spec: v1beta1.ComponentDefinitionSpec{
				Extends:   "webservice",
				Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: "parameter: $super.parameter & {port: *8080 | int}\n"}},
			},
		}
		h = startHarness(Options{}, append(explainFixtures(), child)...)
		var out ExplainDefinitionOutput
		res := h.call("explain_definition", map[string]any{"name": "webservice-plus", "type": "component"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Extends).To(Equal("webservice"))
		Expect(out.Meta.Warnings).To(ContainElement(ContainSubstring("extends another")))
	})

	It("warns that a child trait takes the attributes it leaves open from its parent", func() {
		child := &v1beta1.TraitDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "expose-team", Namespace: types.DefaultKubeVelaNS},
			Spec: v1beta1.TraitDefinitionSpec{
				Extends:       "expose",
				ConflictsWith: []string{"gateway-team"},
				PodDisruptive: true,
				Schematic:     &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: "$super: properties: {}\n"}},
			},
		}
		full := &v1beta1.TraitDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "expose-pinned", Namespace: types.DefaultKubeVelaNS},
			Spec: v1beta1.TraitDefinitionSpec{
				Extends:             "expose",
				AppliesToWorkloads:  []string{"deployments.apps"},
				AppliesToComponents: []string{"webservice"},
				ConflictsWith:       []string{"gateway-team"},
				WorkloadRefPath:     "spec.workloadRef",
				Stage:               "PostDispatch",
				PodDisruptive:       true,
				ManageWorkload:      true,
				ControlPlaneOnly:    true,
				RevisionEnabled:     true,
				Schematic:           &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: "$super: properties: {}\n"}},
			},
		}
		h = startHarness(Options{Namespaces: []string{"team-a"}}, append(explainFixtures(), child, full)...)
		var out ExplainDefinitionOutput
		res := h.call("explain_definition", map[string]any{"name": "expose-team", "type": "trait"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Trait.AppliesToComponents).To(BeEmpty())
		Expect(out.Meta.Warnings).To(ContainElement(
			`this trait extends "expose" and leaves appliesToWorkloads, appliesToComponents, workloadRefPath, stage, manageWorkload, controlPlaneOnly, revisionEnabled empty or false; when definition inheritance is enabled it takes them from its parent, so explain the parent for their values`))

		var pinned ExplainDefinitionOutput
		res = h.call("explain_definition", map[string]any{"name": "expose-pinned", "type": "trait"}, &pinned)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(pinned.Meta.Warnings).NotTo(ContainElement(ContainSubstring("takes them from its parent")))

		var parent ExplainDefinitionOutput
		h.call("explain_definition", map[string]any{"name": "expose", "type": "trait"}, &parent)
		Expect(parent.Meta.Warnings).NotTo(ContainElement(ContainSubstring("takes them from its parent")))
	})

	It("returns the definition's metadata and the inspection error for a template that does not parse", func() {
		broken := &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "broken", Namespace: types.DefaultKubeVelaNS, Annotations: map[string]string{types.AnnoDefinitionDescription: "half written"}},
			Spec:       v1beta1.ComponentDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: "output: {"}}},
		}
		h = startHarness(Options{}, append(explainFixtures(), broken)...)
		var out ExplainDefinitionOutput
		res := h.call("explain_definition", map[string]any{"name": "broken", "type": "component"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Description).To(Equal("half written"))
		Expect(out.InspectionError).NotTo(BeEmpty())
		Expect(out.Meta.Warnings).To(ContainElement(ContainSubstring("parameter schema unavailable")))
	})

	It("marks the answer truncated and warns when the consumer scan is incomplete", func() {
		failApps := &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*v1beta1.ApplicationList); ok {
				return errors.New("applications forbidden")
			}
			return c.List(ctx, list, opts...)
		}}
		h = startHarnessIntercepted(Options{}, nil, failApps, explainFixtures()...)
		var out ExplainDefinitionOutput
		res := h.call("explain_definition", map[string]any{"name": "webservice"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Consumers.Error).To(ContainSubstring("applications forbidden"))
		Expect(out.Meta.Truncated).To(BeTrue())
		Expect(out.Meta.Warnings).To(ContainElement(ContainSubstring("consumer scan incomplete: ")))
	})

	It("reports a namespace restriction set only by the annotation", func() {
		objs := explainFixtures()
		webservice := objs[1].(*v1beta1.ComponentDefinition)
		webservice.Annotations[oam.AnnotationRestrictNamespaces] = "team-a,prod-*"
		h = startHarness(Options{}, objs...)
		var out ExplainDefinitionOutput
		h.call("explain_definition", map[string]any{"name": "webservice", "type": "component"}, &out)
		Expect(out.RestrictedToNamespaces).To(Equal([]string{"team-a", "prod-*"}))
	})

	It("says the listed revisions may not be the newest when the revision scan stopped at its bound", func() {
		old := maxRevisionsScanned
		maxRevisionsScanned = 2
		DeferCleanup(func() { maxRevisionsScanned = old })
		paged := &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			if l, ok := list.(*v1beta1.DefinitionRevisionList); ok {
				l.Continue = "more"
			}
			return nil
		}}
		h = startHarnessIntercepted(Options{}, nil, paged, explainFixtures()...)
		var out ExplainDefinitionOutput
		h.call("explain_definition", map[string]any{"name": "webservice", "type": "component"}, &out)
		Expect(out.Meta.Truncated).To(BeTrue())
		Expect(out.Revisions).To(HaveLen(2), "the scan stops at the bound, not at the end of the page that reached it")
		Expect(out.Meta.Warnings).To(ContainElement(ContainSubstring("revision scan stopped after 2 entries; the listed revisions are the newest of those read, not necessarily the newest overall")))
		Expect(out.Meta.Warnings).NotTo(ContainElement(ContainSubstring("than the 10 newest listed")))
	})

	It("reports an unknown definition", func() {
		h = startHarness(Options{}, explainFixtures()...)
		res := h.call("explain_definition", map[string]any{"name": "ghost"}, nil)
		Expect(errorText(res)).To(ContainSubstring("not found"))
	})
})

var _ = Describe("template inspection", func() {
	It("lists patchOutputs and surfaces built by expressions, and flags computed top-level fields", func() {
		facts := inspectTemplate(`
patch: base & {spec: replicas: 2}
patchOutputs: ingress: {apiVersion: "networking.k8s.io/v1", kind: "Ingress"}
parameter: {}
`)
		paths := map[string]ProducedResource{}
		for _, p := range facts.Produces {
			paths[p.Path] = p
		}
		Expect(paths).To(HaveKey("patch"), "an expression still patches the workload")
		Expect(paths["patch"].Kind).To(BeEmpty())
		Expect(paths["patchOutputs.ingress"].Kind).To(Equal("Ingress"))
		Expect(facts.Dynamic).To(BeFalse())

		dynamic := inspectTemplate("\"\\(parameter.name)\": {kind: \"ConfigMap\"}\nparameter: name: string\n")
		Expect(dynamic.Err).To(BeEmpty())
		Expect(dynamic.Dynamic).To(BeTrue())
	})

	It("flags an embed inside a top-level comprehension as computed, like a bare top-level embed", func() {
		for _, tpl := range []string{
			"_p: patch: spec: replicas: 2\nif parameter.on { _p }\nparameter: on: bool\n",
			"_p: patch: spec: replicas: 2\nfor _, x in [1] { _p }\nparameter: {}\n",
		} {
			facts := inspectTemplate(tpl)
			Expect(facts.Err).To(BeEmpty(), tpl)
			Expect(facts.Dynamic).To(BeTrue(), tpl)
		}
		Expect(inspectTemplate("if parameter.on { patch: spec: replicas: 2 }\nparameter: on: bool\n").Dynamic).To(BeFalse(),
			"a conditional field with a static name is still read statically")
	})

	It("reads a struct literal embedded at the top level statically, and still flags a computed label inside it", func() {
		literal := inspectTemplate("{ patch: spec: replicas: 2 }\nparameter: {}\n")
		Expect(literal.Err).To(BeEmpty())
		Expect(literal.Dynamic).To(BeFalse(), "every field of a literal embed is enumerable")
		Expect(literal.Produces).To(ContainElement(HaveField("Path", "patch")))

		computed := inspectTemplate("{ \"\\(parameter.name)\": {kind: \"ConfigMap\"} }\nparameter: name: string\n")
		Expect(computed.Err).To(BeEmpty())
		Expect(computed.Dynamic).To(BeTrue())
	})

	It("detects $super as a reference, not as text in a comment or a string", func() {
		Expect(refersToParent("parameter: $super.parameter & {port: int}\n")).To(BeTrue())
		Expect(refersToParent("// mentions $super in a comment\nparameter: name: string\n")).To(BeFalse())
		Expect(refersToParent("parameter: note: *\"$super is not a reference here\" | string\n")).To(BeFalse())
	})

	It("tolerates a template that does not parse", func() {
		facts := inspectTemplate("output: {")
		Expect(facts.Err).NotTo(BeEmpty())
		Expect(facts.Produces).To(BeEmpty())
	})

	It("ignores references inside the parameter block itself", func() {
		facts := inspectTemplate("parameter: {a: string, b: parameter.a}\noutput: kind: \"ConfigMap\"\n")
		Expect(facts.Usage).To(BeEmpty())
		Expect(facts.Produces).To(ConsistOf(ProducedResource{Path: "output", Kind: "ConfigMap"}))
	})
})
