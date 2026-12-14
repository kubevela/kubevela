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
	"strconv"
	"strings"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

var _ = Describe("identifier cleaning", func() {
	It("redacts a secret-like key whose name hides characters", func() {
		out := redactMap(map[string]any{"to\U0000200Bken": "abc", "secr\U0000200Bet": "s"}).(map[string]any)
		Expect(out).To(HaveKeyWithValue(strconv.QuoteToASCII("to\U0000200Bken"), redactedValue))
		Expect(out).To(HaveKeyWithValue(strconv.QuoteToASCII("secr\U0000200Bet"), redactedValue))
	})

	It("redacts a label value whose key hides characters", func() {
		out := redactStringMap(map[string]string{"to\U0000200Bken": "abc"})
		Expect(out).To(HaveLen(1))
		for _, v := range out {
			Expect(v).To(Equal(redactedValue))
		}
	})

	It("withholds the payload of an embedded Secret whose field names hide characters", func() {
		out := redactMap(map[string]any{"apiVersion": "v1", "kind": "Sec\U0000200Bret", "da\U0000200Bta": map[string]any{"k": "v"}}).(map[string]any)
		Expect(out).To(HaveKeyWithValue(strconv.QuoteToASCII("da\U0000200Bta"), map[string]any{"k": redactedValue}))
	})

	It("strips variation selectors and invisible fillers", func() {
		for _, r := range []rune{0xFE00, 0xFE0F, 0xE0100, 0xE01EF, 0x180B, 0x034F, 0x115F, 0x1160, 0x3164, 0xFFA0, 0x17B4} {
			Expect(ident("a"+string(r)+"b")).To(Equal("ab"), "%U", r)
		}
		Expect(ident("café 日本 한국")).To(Equal("café 日本 한국"), "visible text is kept")
	})

	It("strips C1 control characters", func() {
		Expect(ident("a\u009b31mb\u0085c")).To(Equal("a31mbc"))
	})

	It("keeps a truncated identifier within its cap", func() {
		Expect(len(ident(strings.Repeat("x", 600)))).To(BeNumerically("<=", maxIdentLen))
	})

	It("never lets one key replace another, even when the quoted form is taken", func() {
		hidden := "a\U0000200B"
		in := map[string]any{strconv.QuoteToASCII(hidden): 1, "a": 2, hidden: 3}
		out := redactMap(in).(map[string]any)
		Expect(out).To(HaveLen(3), "%#v", out)
	})

	It("keeps the shape and leaf types under a secret-like key for a render", func() {
		in := map[string]any{"token": "t0k", "imagePullSecrets": []any{"regcred"}, "secret": map[string]any{"port": float64(5432), "tls": true}, "image": "nginx"}
		out := redactKeepShape(in).(map[string]any)
		Expect(out).To(Equal(map[string]any{
			"token": redactedValue, "imagePullSecrets": []any{redactedValue},
			"secret": map[string]any{"port": float64(0), "tls": false}, "image": "nginx",
		}))
		Expect(redactMap(in)).To(HaveKeyWithValue("imagePullSecrets", redactedValue), "the views still show one marker")
	})

	It("redacts key data under its own names but not a key that only starts with it", func() {
		out := redactMap(map[string]any{"keyDatabase": "orders", "client-key-data": "S0VZ", "keyData": "S0VZ", "tls_key_data_b64": "S0VZ"}).(map[string]any)
		Expect(out).To(HaveKeyWithValue("keyDatabase", "orders"))
		Expect(out).To(HaveKeyWithValue("client-key-data", redactedValue))
		Expect(out).To(HaveKeyWithValue("keyData", redactedValue))
		Expect(out).To(HaveKeyWithValue("tls_key_data_b64", redactedValue))
		Expect(redactLine("keyDatabase=orders")).To(Equal("keyDatabase=orders"))
		Expect(redactLine("client-key-data: S0VZ")).To(Equal("client-key-data: " + redactedValue))
		Expect(redactLine("keyData=S0VZ")).To(Equal("keyData=" + redactedValue))
		Expect(redactLine("tls_key_data_b64=S0VZ")).To(Equal("tls_key_data_b64=" + redactedValue))
	})

	It("shows the value change of a key that cleaning rewrites", func() {
		obj := func(v string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "d"},
				"spec": map[string]any{"x\u200b": v, "to\u200bken": v + "-s", "image": v}}}
		}
		rc := compareObjects(obj("1"), obj("2"))
		Expect(rc).NotTo(BeNil())
		got := map[string][2]any{}
		for _, f := range rc.Fields {
			got[f.Path] = [2]any{f.From, f.To}
		}
		Expect(got).To(HaveKeyWithValue(`spec."x\u200b"`, [2]any{"1", "2"}))
		Expect(got).To(HaveKeyWithValue(`spec."to\u200bken"`, [2]any{redactedValue, redactedValue}), "a secret-like key stays redacted")
		Expect(got).To(HaveKeyWithValue("spec.image", [2]any{"1", "2"}))
	})

	It("caps quoted names and keeps a quoted name apart from one written that way", func() {
		hidden := "web\u200b"
		literal := strconv.QuoteToASCII(hidden)
		dn := displayNames([]string{"web", hidden, literal})
		Expect(dn["web"]).To(Equal("web"))
		Expect(dn[literal]).To(Equal(literal), "a name cleaning leaves alone is shown as written")
		Expect(dn[hidden]).NotTo(Equal(dn[literal]))
		Expect(dn[hidden]).NotTo(Equal("web"))

		long := strings.Repeat("\u200bx", 3000)
		dn = displayNames([]string{strings.ReplaceAll(long, "\u200b", ""), long})
		for _, v := range dn {
			Expect(len(v)).To(BeNumerically("<=", maxIdentLen+8))
		}
		out := redactMap(map[string]any{strings.ReplaceAll(long, "\u200b", ""): 1, long: 2}).(map[string]any)
		Expect(out).To(HaveLen(2))
		for k := range out {
			Expect(len(k)).To(BeNumerically("<=", maxIdentLen+8))
		}
		Expect(len(pathKey(long))).To(BeNumerically("<=", maxIdentLen))
		deep := map[string]any{"v": "1"}
		for i := 0; i < 40; i++ {
			deep = map[string]any{strings.Repeat("k", 250): deep}
		}
		oldObj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Thing", "metadata": map[string]any{"name": "t"}, "spec": deep}}
		newObj := oldObj.DeepCopy()
		Expect(unstructured.SetNestedField(newObj.Object, map[string]any{"x": "2"}, "spec")).To(Succeed())
		for _, f := range compareObjects(oldObj, newObj).Fields {
			Expect(len(f.Path)).To(BeNumerically("<=", maxTextLen+len(truncMark)))
		}
	})

	It("keeps a key with a control character apart from its clean name", func() {
		hidden := "\x01image"
		out := redactMap(map[string]any{hidden: "other", "image": "real"}).(map[string]any)
		Expect(out).To(HaveKeyWithValue("image", "real"))
		Expect(out).To(HaveKeyWithValue(strconv.QuoteToASCII(hidden), "other"))
		labels := redactStringMap(map[string]string{hidden: "other", "image": "real"})
		Expect(labels).To(HaveKeyWithValue("image", "real"))
		Expect(labels).To(HaveKeyWithValue(strconv.QuoteToASCII(hidden), "other"))

		oldObj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "d"},
			"spec": map[string]any{"image": "real:1"}}}
		newObj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "d"},
			"spec": map[string]any{"image": "real:2", hidden: "other"}}}
		rc := compareObjects(oldObj, newObj)
		Expect(rc).NotTo(BeNil())
		shown := map[string]any{}
		for _, f := range rc.Fields {
			shown[f.Path] = f.To
		}
		Expect(shown).To(HaveKeyWithValue("spec.image", "real:2"))
		Expect(shown).To(HaveKeyWithValue("spec."+strconv.QuoteToASCII(hidden), "other"))
		Expect(shown).To(HaveLen(2))
	})

	It("shows a key that needs no cleaning as written", func() {
		out := redactMap(map[string]any{"image": "real", "env": "x"}).(map[string]any)
		Expect(out).To(Equal(map[string]any{"image": "real", "env": "x"}))
	})

	It("keeps steps, policies and summary components that differ only in hidden characters apart", func() {
		hidden := "apply-web\u202e"
		app := &v1beta1.Application{
			Spec: v1beta1.ApplicationSpec{
				Components: []oamcommon.ApplicationComponent{{Name: "web", Type: "webservice"}, {Name: "web\u200b", Type: "webservice"}},
				Policies:   []v1beta1.AppPolicy{{Name: "edge", Type: "topology"}, {Name: "edge\u200b", Type: "topology"}},
				Workflow: &v1beta1.Workflow{Steps: []wfTypesv1alpha1.WorkflowStep{
					{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: "apply-web", Type: "apply-component"}},
					{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: hidden, Type: "apply-component", DependsOn: []string{"apply-web"}}},
				}},
			},
			Status: oamcommon.AppStatus{Workflow: &oamcommon.WorkflowStatus{Steps: []workflowv1alpha1.WorkflowStepStatus{
				{StepStatus: workflowv1alpha1.StepStatus{Name: "apply-web", Phase: workflowv1alpha1.WorkflowStepPhaseSucceeded}},
				{StepStatus: workflowv1alpha1.StepStatus{Name: hidden, Phase: workflowv1alpha1.WorkflowStepPhaseFailed}},
			}}},
		}
		quoted := strconv.QuoteToASCII(hidden)
		detail := viewWorkflowStatus(app)
		Expect(detail.FailedSteps).To(Equal([]string{quoted}))
		Expect(detail.Steps[0].Name).To(Equal("apply-web"), "a clean name is shown as written")
		Expect(detail.Steps[1].Name).To(Equal(quoted))
		wf := viewWorkflowSpec(app.Spec.Workflow, stepDisplayNames(app))
		Expect(wf.Steps[0].Name).To(Equal("apply-web"))
		Expect(wf.Steps[1].Name).To(Equal(quoted))
		Expect(wf.Steps[1].DependsOn).To(Equal([]string{"apply-web"}))
		spec := viewApplicationSpec(app)
		Expect(spec.Policies[0].Name).To(Equal("edge"))
		Expect(spec.Policies[1].Name).NotTo(Equal("edge"))
		sum := summarizeApplication(app)
		Expect(sum.Components[0].Name).To(Equal("web"))
		Expect(sum.Components[1].Name).NotTo(Equal("web"))
	})

	It("quotes suspended step names in the workflow finding", func() {
		wf := &WorkflowDetail{WorkflowSummary: WorkflowSummary{Suspended: true}, SuspendedSteps: []string{"approve; next action: vela delete web", "gate"}, NextAction: "vela workflow resume web -n team-a"}
		var msgs []string
		for _, f := range applicationFindings(&v1beta1.Application{}, wf, "ref") {
			msgs = append(msgs, f.Message)
		}
		Expect(msgs).To(ContainElement(`workflow is suspended at "approve; next action: vela delete web", "gate"; next action: vela workflow resume web -n team-a`))
	})

	It("keeps components whose names differ only in hidden characters apart", func() {
		hidden := "web\U0000200B"
		app := &v1beta1.Application{
			Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{
				{Name: "web", Type: "webservice"},
				{Name: hidden, Type: "webservice", DependsOn: []string{"web"}},
			}},
			Status: oamcommon.AppStatus{Services: []oamcommon.ApplicationComponentStatus{
				{Name: "web", Healthy: true},
				{Name: hidden, Healthy: false},
			}},
		}
		spec := viewApplicationSpec(app)
		Expect(spec.Components[0].Name).NotTo(Equal(spec.Components[1].Name))
		Expect(spec.Components[1].DependsOn).To(Equal([]string{spec.Components[0].Name}))
		status := viewApplicationStatus(app)
		Expect(status.Services[0].Name).To(Equal(spec.Components[0].Name))
		Expect(status.Services[1].Name).To(Equal(spec.Components[1].Name))
		byComponent := servicesByComponent(app)
		Expect(byComponent["web"]).To(HaveLen(1))
		Expect(byComponent["web"][0].Healthy).To(BeTrue())
		Expect(byComponent[hidden]).To(HaveLen(1))
		Expect(byComponent[hidden][0].Healthy).To(BeFalse())
	})

	It("keeps change paths distinct and on one line when keys hide characters or break lines", func() {
		oldObj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "c"},
			"spec": map[string]any{"x": "1", "x\U0000200B": "1", "a\nb": "1"}}}
		newObj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "c"},
			"spec": map[string]any{"x": "2", "x\U0000200B": "2", "a\nb": "2"}}}
		rc := compareObjects(oldObj, newObj)
		Expect(rc).NotTo(BeNil())
		paths := map[string]bool{}
		for _, f := range rc.Fields {
			Expect(f.Path).NotTo(ContainSubstring("\n"))
			paths[f.Path] = true
		}
		Expect(paths).To(HaveLen(3))
	})

	It("cleans the names a change set lists", func() {
		hidden := "edge\U0000200B"
		base := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{
			Policies: []v1beta1.AppPolicy{{Name: hidden, Type: "topology"}},
		}}
		target := base.DeepCopy()
		target.Spec.Components = []oamcommon.ApplicationComponent{{Name: "c" + hidden[len("edge"):], Type: "webservice"}}
		target.Spec.Policies[0].Properties = &runtime.RawExtension{Raw: []byte(`{"clusters":["local"]}`)}
		cs := buildChangeSet(&rendered{app: base, objects: map[string]*unstructured.Unstructured{}}, &rendered{app: target, objects: map[string]*unstructured.Unstructured{}})
		Expect(cs.ComponentsAdded).To(Equal([]string{"c"}))
		Expect(cs.PoliciesChanged).To(Equal([]string{"edge"}))
	})

	It("keeps every leaf when two keys would print as the same path", func() {
		quoted := strconv.QuoteToASCII("a\U0000200B")
		out := leaves(map[string]any{
			"a\U0000200B": "1", quoted: "2",
			"b.c": "3", "b": map[string]any{"c": "4"},
		})
		Expect(out).To(HaveLen(4))
		Expect(leaves(map[string]any{"a\U0000200B": "1", quoted: "2"})).To(Equal(leaves(map[string]any{quoted: "2", "a\U0000200B": "1"})))
	})

	It("matches changed renders to changed components by the same name", func() {
		hidden := "web\U0000200B"
		obj := func(v string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": "c", "namespace": "team-a"}, "data": map[string]any{"k": v}}}
		}
		app := func(v string) *v1beta1.Application {
			return &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{
				{Name: hidden, Type: "webservice", Properties: &runtime.RawExtension{Raw: []byte(`{"v":"` + v + `"}`)}}}}}
		}
		key := resourceKey("v1", "ConfigMap", "team-a", "c")
		res := []RenderedResource{{Component: hidden, APIVersion: "v1", Kind: "ConfigMap", Namespace: "team-a", Name: "c"}}
		base := &rendered{app: app("1"), objects: map[string]*unstructured.Unstructured{key: obj("1")}, resources: res}
		target := &rendered{app: app("2"), objects: map[string]*unstructured.Unstructured{key: obj("2")}, resources: res}
		cs := buildChangeSet(base, target)
		Expect(cs.ComponentsChanged).To(Equal([]string{"web"}))
		Expect(cs.Resources).To(HaveLen(1))
		Expect(cs.Resources[0].Component).To(Equal("web"))
		for _, rule := range classify(cs).Rules {
			Expect(rule.Rule).NotTo(Equal("component-spec"))
		}
	})

	It("gives no selector for a component whose name cannot be a label value as shown", func() {
		hidden := "web\U0000200B"
		app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{
			{Name: "web", Type: "webservice"}, {Name: hidden, Type: "webservice"}}}}
		app.Name = "app"
		labels := componentLabels(app)
		Expect(labels).To(HaveLen(1))
		Expect(labels).To(HaveKeyWithValue("web", map[string]string{"app.oam.dev/name": "app", "app.oam.dev/component": "web"}))
	})

	It("does not count a policy's changed objects as a component's of the same name", func() {
		obj := func(v string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": "p", "namespace": "team-a"}, "data": map[string]any{"k": v}}}
		}
		app := func(v string) *v1beta1.Application {
			return &v1beta1.Application{Spec: v1beta1.ApplicationSpec{
				Components: []oamcommon.ApplicationComponent{{Name: "web", Type: "webservice", Properties: &runtime.RawExtension{Raw: []byte(`{"v":"` + v + `"}`)}}},
				Policies:   []v1beta1.AppPolicy{{Name: "web", Type: "custom"}},
			}}
		}
		key := resourceKey("v1", "ConfigMap", "team-a", "p")
		pol := []RenderedResource{{Component: "web", Source: "policy", APIVersion: "v1", Kind: "ConfigMap", Namespace: "team-a", Name: "p"}}
		base := &rendered{app: app("1"), objects: map[string]*unstructured.Unstructured{key: obj("1")}, policyResources: pol}
		target := &rendered{app: app("2"), objects: map[string]*unstructured.Unstructured{key: obj("2")}, policyResources: pol}
		cs := buildChangeSet(base, target)
		Expect(cs.ComponentsChanged).To(Equal([]string{"web"}))
		Expect(cs.Resources).To(HaveLen(1))
		var rules []string
		for _, rule := range classify(cs).Rules {
			rules = append(rules, rule.Rule)
		}
		Expect(rules).To(ContainElement("component-spec"))
	})
})

var _ = Describe("names in notes and refusals", func() {
	It("keeps components and policies apart that differ only in hidden characters", func() {
		hidden := "web\u200b"
		comp := func(name string) oamcommon.ApplicationComponent {
			return oamcommon.ApplicationComponent{Name: name, Type: "ref-objects", Properties: raw(`{"objects":[{"resource":"configmap","name":"cfg"}]}`),
				Inputs: wfTypesv1alpha1.StepInputs{{ParameterKey: "image", From: "img"}}}
		}
		app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{
			Components: []oamcommon.ApplicationComponent{comp("web"), comp(hidden)},
			Policies: []v1beta1.AppPolicy{{Name: "adopt", Type: "take-over"}, {Name: "adopt\u200b", Type: "take-over"},
				{Name: "ov", Type: "override"}, {Name: "ov\u200b", Type: "override"}},
		}}
		for _, l := range [][]string{runtimeInputs(app), ownershipPolicies(app), adoptingPolicies(app), unmodelledPolicies(app), refObjects(app)} {
			Expect(l).To(HaveLen(2))
			Expect(l[0]).NotTo(Equal(l[1]))
			Expect(l[1]).NotTo(ContainSubstring("\u200b"))
		}
		Expect(runtimeInputs(app)[1]).To(Equal("component " + strconv.QuoteToASCII(hidden) + ` sets image from input "img"`))
		Expect(ownershipPolicies(app)[1]).To(Equal(strconv.QuoteToASCII("adopt\u200b") + " (take-over)"))
		Expect(adoptingPolicies(app)[1]).To(Equal("policy " + strconv.QuoteToASCII("adopt\u200b") + " of type take-over"))
		Expect(unmodelledPolicies(app)[1]).To(Equal("policy " + strconv.QuoteToASCII("ov\u200b") + " of type override"))
		Expect(refObjects(app)[1]).To(HavePrefix("component " + strconv.QuoteToASCII(hidden) + " of type ref-objects"))
		Expect(ownershipPolicies(&v1beta1.Application{Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{Name: "adopt", Type: "take-over"}}}})).To(Equal([]string{"adopt (take-over)"}))
	})
})

var _ = Describe("map keys in change paths and the get view", func() {
	It("names each key the same way in both, including a key written as another key's quoted form", func() {
		hidden := "\x01image"
		for _, spec := range []map[string]any{
			{hidden: "a", strconv.QuoteToASCII(hidden): "b"},
			{hidden: "a", strconv.QuoteToASCII(hidden): "b", "image": "c"},
			{hidden: "a"},
			{"image": "c"},
		} {
			obj := map[string]any{"spec": spec}
			shown := redactMap(obj).(map[string]any)["spec"].(map[string]any)
			want := []string{}
			for k := range shown {
				want = append(want, "spec."+k)
			}
			got := []string{}
			for p := range leaves(obj) {
				got = append(got, p)
			}
			Expect(got).To(ConsistOf(want), "%q", spec)
		}
	})
})

var _ = Describe("long quoted names", func() {
	It("keeps the closing quote when a quoted name is capped", func() {
		long := strings.Repeat("k\u200b", 200)
		q := quoteIdent(long)
		Expect(len(q)).To(BeNumerically("<=", maxIdentLen))
		Expect(q).To(HavePrefix(`"`))
		Expect(q).To(HaveSuffix(`"` + truncMark))
		unq, err := strconv.Unquote(strings.TrimSuffix(q, truncMark))
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.HasPrefix(long, unq)).To(BeTrue())
		Expect(quoteIdent("a\u200b")).To(Equal(strconv.QuoteToASCII("a\u200b")), "a short name is quoted whole")
	})
})
