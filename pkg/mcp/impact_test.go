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
	"fmt"
	"strings"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// consumerApp declares one webservice component.
func consumerApp(name string) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{
			{Name: name, Type: "webservice", Properties: raw(`{"image":"nginx:1.27"}`)},
		}},
	}
}

// proposedWebservice is the cluster's webservice template with one extra
// rendered label, as a definition object in YAML.
func proposedWebservice(template string) string {
	return fmt.Sprintf(`apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: webservice
  namespace: vela-system
spec:
  version: 2.1.0
  schematic:
    cue:
      template: |
%s`, indent(template, "        "))
}

func indent(s, prefix string) string {
	out := ""
	for _, line := range splitLines(s) {
		out += prefix + line + "\n"
	}
	return out
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

const labeledWebserviceTemplate = `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: labels: tier: "frontend"
	spec: template: spec: containers: [{
		image: parameter.image
		ports: [{containerPort: parameter.port}]
	}]
}
parameter: {
	image: string
	port: *80 | int
}
`

const breakingWebserviceTemplate = `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: labels: tier: parameter.tier
	spec: template: spec: containers: [{
		image: parameter.image
	}]
}
parameter: {
	image: string
	tier:  string
}
`

// secretMountsTemplate types the list and map parameters that sit under
// secret-like names, the way the shipped webservice does.
const secretMountsTemplate = `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	spec: template: spec: {
		containers: [{image: parameter.image}]
		if parameter.imagePullSecrets != _|_ {
			imagePullSecrets: [for s in parameter.imagePullSecrets {name: s}]
		}
	}
}
parameter: {
	image: string
	imagePullSecrets?: [...string]
	volumeMounts?: secret?: [...{name: string, mountPath: string, secretName: string}]
}
`

// proposedSecretMounts adds a label and mounts the secret volumes, so the
// change set lists the secret names among its added fields.
var proposedSecretMounts = proposedWebservice(strings.NewReplacer(
	"kind:       \"Deployment\"", "kind:       \"Deployment\"\n\tmetadata: labels: tier: \"frontend\"",
	"containers: [{image: parameter.image}]", "containers: [{image: parameter.image}]\n\t\tif parameter.volumeMounts != _|_ if parameter.volumeMounts.secret != _|_ {\n\t\t\tvolumes: [for v in parameter.volumeMounts.secret {name: v.name, secret: secretName: v.secretName}]\n\t\t}",
).Replace(secretMountsTemplate))

var _ = Describe("diff_definition_impact", func() {
	var h *harness

	AfterEach(func() {
		if h != nil {
			h.close()
			h = nil
		}
	})

	fixtures := func() []client.Object {
		return append(platformFixtures(), consumerApp("shop"), consumerApp("blog"),
			&v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "team-a"},
				Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{
					{Name: "other", Type: "worker", Properties: raw(`{"image":"nginx"}`)},
				}},
			})
	}

	It("lists consumers without rendering when no proposed copy is given", func() {
		h = startHarness(Options{}, fixtures()...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{"name": "webservice"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Consumers.Count).To(Equal(2))
		Expect(out.Consumers.Applications).To(ConsistOf("team-a/blog", "team-a/shop"))
		Expect(out.Impacts).To(BeEmpty())
		Expect(out.Evidence).To(ContainElement(ContainSubstring("without rendering")))
	})

	It("renders every consumer against the proposed copy and diffs each", func() {
		h = startHarness(Options{}, fixtures()...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "webservice",
			"definition": proposedWebservice(labeledWebserviceTemplate),
		}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.DefinitionChanged).To(HaveValue(BeTrue()))
		Expect(out.Impacts).To(HaveLen(2))
		for _, impact := range out.Impacts {
			Expect(impact.RenderError).To(BeEmpty())
			Expect(impact.Unchanged).To(BeFalse())
			Expect(impact.ChangeSet).NotTo(BeNil())
			Expect(impact.ChangeSet.Resources).To(HaveLen(1))
			Expect(impact.ChangeSet.Resources[0].Action).To(Equal(ActionModify))
			Expect(toJSON(impact.ChangeSet.Resources[0].Fields)).To(ContainSubstring("metadata.labels.tier"))
			Expect(impact.Risk).NotTo(BeNil())
		}
		Expect(out.Meta.Source).To(Equal(SourceMixed))
	})

	It("reports a consumer the proposed copy no longer renders as that application's error", func() {
		h = startHarness(Options{}, fixtures()...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "webservice",
			"definition": proposedWebservice(breakingWebserviceTemplate),
		}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Impacts).To(HaveLen(2))
		for _, impact := range out.Impacts {
			Expect(impact.RenderError).NotTo(BeEmpty(), impact.Name)
			Expect(impact.ChangeSet).To(BeNil())
			Expect(impact.Risk).To(BeNil(), "a broken consumer carries no risk class; its absence is blocking, not safe")
		}
	})

	It("says when the proposed copy is identical and every impact is unchanged", func() {
		h = startHarness(Options{}, fixtures()...)
		// the identical copy is the cluster's own, exported the way an author
		// would export it before an edit
		live := &v1beta1.ComponentDefinition{}
		Expect(h.cli.Get(h.ctx, client.ObjectKey{Namespace: "vela-system", Name: "webservice"}, live)).To(Succeed())
		live.TypeMeta = metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.ComponentDefinitionKind}
		raw, err := yaml.Marshal(live)
		Expect(err).NotTo(HaveOccurred())
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "webservice",
			"definition": string(raw),
		}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.DefinitionChanged).To(HaveValue(BeFalse()))
		Expect(out.Impacts).To(HaveLen(2))
		for _, impact := range out.Impacts {
			Expect(impact.Unchanged).To(BeTrue(), impact.Name)
		}
	})

	It("bounds how many consumers it renders and says so", func() {
		old := maxImpactApps
		maxImpactApps = 1
		DeferCleanup(func() { maxImpactApps = old })
		h = startHarness(Options{}, fixtures()...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "webservice",
			"definition": proposedWebservice(labeledWebserviceTemplate),
		}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Consumers.Count).To(Equal(2))
		Expect(out.Impacts).To(HaveLen(1))
		Expect(out.Meta.Truncated).To(BeTrue())
	})

	It("refuses a proposed copy whose name does not match", func() {
		h = startHarness(Options{}, fixtures()...)
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "worker",
			"definition": proposedWebservice(labeledWebserviceTemplate),
		}, nil)
		Expect(errorText(res)).To(ContainSubstring("named"))
	})

	It("refuses a proposed copy whose kind does not match the type", func() {
		h = startHarness(Options{}, fixtures()...)
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "webservice",
			"type":       "trait",
			"definition": proposedWebservice(labeledWebserviceTemplate),
		}, nil)
		Expect(errorText(res)).To(ContainSubstring("expected a TraitDefinition"))
	})

	It("scans only the allowed namespaces under a restriction", func() {
		h = startHarness(Options{Namespaces: []string{"team-b"}}, fixtures()...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{"name": "webservice"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Consumers.Count).To(BeZero())
		Expect(out.Consumers.NamespacesScanned).To(Equal([]string{"team-b"}))
	})

	It("names only the namespaces it read when a list fails, and goes on to the next", func() {
		failTeamA := &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			lo := &client.ListOptions{}
			lo.ApplyOptions(opts)
			if _, ok := list.(*v1beta1.ApplicationList); ok && lo.Namespace == "team-a" {
				return errors.New("applications forbidden")
			}
			return c.List(ctx, list, opts...)
		}}
		blog := consumerApp("blog")
		blog.Namespace = "team-b"
		h = startHarnessIntercepted(Options{Namespaces: []string{"team-a", "team-b"}}, nil, failTeamA, append(platformFixtures(), consumerApp("shop"), blog)...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{"name": "webservice"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Consumers.NamespacesScanned).To(Equal([]string{"team-b"}))
		Expect(out.Consumers.Applications).To(Equal([]string{"team-b/blog"}))
		Expect(out.Consumers.Error).To(ContainSubstring("team-a"))
		Expect(out.Meta.Truncated).To(BeTrue())
	})

	It("says the consumer scan failed instead of claiming a live count when nothing was read", func() {
		failApps := &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*v1beta1.ApplicationList); ok {
				return errors.New("applications forbidden")
			}
			return c.List(ctx, list, opts...)
		}}
		for _, opts := range []Options{{}, {Namespaces: []string{"team-a", "team-b"}}} {
			h = startHarnessIntercepted(opts, nil, failApps, fixtures()...)
			var out DefinitionImpactOutput
			res := h.call("diff_definition_impact", map[string]any{"name": "webservice"}, &out)
			Expect(res.IsError).To(BeFalse(), toJSON(res))
			Expect(out.Consumers.NamespacesScanned).To(BeEmpty())
			Expect(out.Evidence).To(ContainElement("consumer scan failed; see warnings"))
			Expect(out.Evidence).NotTo(ContainElement(ContainSubstring("counted from a live scan")))
			Expect(out.Meta.Warnings).To(ContainElement(ContainSubstring("consumer scan incomplete")))
			h.close()
			h = nil
		}
	})

	It("names every namespace whose scan stopped at the bound", func() {
		old := maxConsumerScan
		maxConsumerScan = 1
		DeferCleanup(func() { maxConsumerScan = old })
		paged := &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			if l, ok := list.(*v1beta1.ApplicationList); ok {
				l.Continue = "more"
			}
			return nil
		}}
		blog := consumerApp("blog")
		blog.Namespace = "team-b"
		h = startHarnessIntercepted(Options{Namespaces: []string{"team-a", "team-b"}}, nil, paged, append(platformFixtures(), consumerApp("shop"), blog)...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{"name": "webservice"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Consumers.Error).To(ContainSubstring("in team-a"))
		Expect(out.Consumers.Error).To(ContainSubstring("in team-b"))
		Expect(out.Meta.Truncated).To(BeTrue())
	})

	It("drops the partial results of a namespace whose list fails on a later page", func() {
		secondPageFails := &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			lo := &client.ListOptions{}
			lo.ApplyOptions(opts)
			l, ok := list.(*v1beta1.ApplicationList)
			if !ok || lo.Namespace != "team-a" {
				return c.List(ctx, list, opts...)
			}
			if lo.Continue != "" {
				return errors.New("applications forbidden")
			}
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			l.Continue = "page-2"
			return nil
		}}
		blog := consumerApp("blog")
		blog.Namespace = "team-b"
		h = startHarnessIntercepted(Options{Namespaces: []string{"team-a", "team-b"}}, nil, secondPageFails, append(platformFixtures(), consumerApp("shop"), blog)...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "webservice",
			"definition": proposedWebservice(labeledWebserviceTemplate),
		}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Consumers.NamespacesScanned).To(Equal([]string{"team-b"}))
		Expect(out.Consumers.Count).To(Equal(1), "team-a/shop came from a namespace that was not fully read")
		Expect(out.Consumers.Applications).To(Equal([]string{"team-b/blog"}))
		Expect(out.Impacts).To(HaveLen(1))
		Expect(out.Impacts[0].Namespace).To(Equal("team-b"))
		Expect(out.Consumers.Error).To(ContainSubstring("team-a"))
	})

	It("renders a consumer with pull secrets and secret mounts, keeping their values out", func() {
		def := &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "websecret", Namespace: "vela-system"},
			Spec:       v1beta1.ComponentDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: secretMountsTemplate}}},
		}
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "ips", Namespace: "team-a"},
			Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{{Name: "ips", Type: "websecret", Properties: raw(
				`{"image":"nginx:1.27","imagePullSecrets":["regcred-a1"],"volumeMounts":{"secret":[{"name":"m","mountPath":"/etc/m","secretName":"db-b2"}]}}`)}}},
		}
		h = startHarness(Options{}, append(platformFixtures(), def, app)...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "websecret",
			"definition": strings.Replace(proposedSecretMounts, "name: webservice", "name: websecret", 1),
		}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Impacts).To(HaveLen(1))
		Expect(out.Impacts[0].RenderError).To(BeEmpty())
		Expect(out.Impacts[0].ChangeSet).NotTo(BeNil())
		Expect(toJSON(out.Impacts[0].ChangeSet.Resources)).To(ContainSubstring("metadata.labels.tier"))
		Expect(toJSON(out.Impacts[0].ChangeSet.Resources)).To(ContainSubstring("volumes[0].secret.secretName"))
		Expect(toJSON(out)).NotTo(ContainSubstring("regcred-a1"))
		Expect(toJSON(out)).NotTo(ContainSubstring("db-b2"))
	})

	It("renders a consumer's external policies with their secret-like values replaced", func() {
		tmpl := "output: {apiVersion: \"example.com/v1\", kind: \"Thing\", metadata: name: context.name, spec: {v: parameter.password, d: parameter.dsn}}\nparameter: {password: string, dsn: string}\n"
		pdef := &v1beta1.PolicyDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "ext-type", Namespace: "vela-system"},
			Spec:       v1beta1.PolicyDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: tmpl}}},
		}
		ext := &v1alpha1.Policy{ObjectMeta: metav1.ObjectMeta{Name: "ext", Namespace: "team-a"}, Type: "ext-type",
			Properties: raw(`{"password":"hunter2-x9","dsn":"postgres://u:pw-x9@db/prod"}`)}
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "pol", Namespace: "team-a"},
			Spec: v1beta1.ApplicationSpec{
				Components: []oamcommon.ApplicationComponent{{Name: "pol", Type: "webservice", Properties: raw(`{"image":"nginx:1.27"}`)}},
				Policies:   []v1beta1.AppPolicy{{Name: "inline", Type: "ext-type", Properties: raw(`{"password":"p","dsn":"d"}`)}},
				Workflow: &v1beta1.Workflow{Steps: []wfTypesv1alpha1.WorkflowStep{{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
					Name: "deploy", Type: "deploy", Properties: raw(`{"policies":["ext"]}`)}}}},
			},
		}
		h = startHarness(Options{}, append(withDeployStep(), pdef, ext, app)...)
		proposed := strings.NewReplacer("kind: ComponentDefinition", "kind: PolicyDefinition", "name: webservice", "name: ext-type").Replace(
			proposedWebservice(strings.Replace(tmpl, "spec: {v:", "spec: {v2: parameter.password, d2: parameter.dsn, v:", 1)))
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{"name": "ext-type", "type": "policy", "definition": proposed}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Impacts).To(HaveLen(1))
		Expect(toJSON(out)).NotTo(ContainSubstring("hunter2-x9"))
		Expect(toJSON(out)).NotTo(ContainSubstring("pw-x9"))
		Expect(out.Impacts[0].RenderError).To(BeEmpty())
		Expect(out.Impacts[0].BaseRenderError).To(BeEmpty())
	})

	It("stays a live result when consumers exist but none was rendered", func() {
		old := maxImpactApps
		maxImpactApps = 0
		DeferCleanup(func() { maxImpactApps = old })
		h = startHarness(Options{}, fixtures()...)
		var out DefinitionImpactOutput
		res := h.call("diff_definition_impact", map[string]any{
			"name":       "webservice",
			"definition": proposedWebservice(labeledWebserviceTemplate),
		}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		Expect(out.Consumers.Count).To(Equal(2), "the consumers exist; only the render budget is zero")
		Expect(out.Impacts).To(BeEmpty())
		Expect(out.Meta.Truncated).To(BeTrue())
		Expect(out.Meta.Warnings).To(ContainElement(ContainSubstring("impact is unknown")))
		Expect(out.Meta.Source).To(Equal(SourceLive), "mixed means a render contributed; none did")
	})
})
