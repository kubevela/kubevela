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
	"fmt"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func modify(kind, name string, fields ...FieldChange) ResourceChange {
	return ResourceChange{APIVersion: "apps/v1", Kind: kind, Namespace: "team-a", Name: name, Action: ActionModify, Fields: fields}
}

// changed is a MODIFY of an object with the given apiVersion.
func changed(apiVersion, kind string, fields ...FieldChange) ResourceChange {
	return ResourceChange{APIVersion: apiVersion, Kind: kind, Namespace: "team-a", Name: "x", Action: ActionModify, Fields: fields}
}

// added is an ADD whose leaves the classifier examines.
func added(apiVersion, kind string, leaves ...FieldChange) ResourceChange {
	return ResourceChange{APIVersion: apiVersion, Kind: kind, Namespace: "team-a", Name: "x", Action: ActionAdd, examined: leaves}
}

func field(path string, from, to any) FieldChange { return FieldChange{Path: path, From: from, To: to} }

func rulesOf(r Risk) []string {
	names := []string{}
	for _, rule := range r.Rules {
		names = append(names, rule.Rule)
	}
	return names
}

// These are the classifier's golden cases: one per rule in the KEP, plus
// the combinations that decide precedence.
var _ = DescribeTable("risk classifier",
	func(cs ChangeSet, wantClass string, wantRules ...string) {
		r := classify(cs)
		Expect(r.Class).To(Equal(wantClass))
		Expect(rulesOf(r)).To(ConsistOf(wantRules))
	},
	Entry("new application with plain resources is LOW",
		ChangeSet{NewApplication: true, Resources: []ResourceChange{{Kind: "Deployment", Name: "web", Action: ActionAdd}, {Kind: "Service", Name: "web", Action: ActionAdd}}},
		RiskLow, "new-application"),
	Entry("new application that adds a Secret is HIGH",
		ChangeSet{NewApplication: true, Resources: []ResourceChange{{Kind: "Deployment", Name: "web", Action: ActionAdd}, {Kind: "Secret", Name: "creds", Action: ActionAdd}}},
		RiskHigh, "new-application", "security-surface"),
	Entry("image tag only is LOW",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.containers[0].image", "nginx:1.26", "nginx:1.27"))}},
		RiskLow, "image-tag"),
	Entry("image repository change is HIGH",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.containers[0].image", "nginx:1.26", "evil.io/nginx:1.26"))}},
		RiskHigh, "image-repository"),
	Entry("scaling is LOW",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.replicas", 2, 5))}},
		RiskLow, "scaling"),
	Entry("env and config are MEDIUM",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.containers[0].env[0].value", "a", "b"), field("spec.template.spec.containers[0].resources.limits.cpu", "1", "2"))}},
		RiskMedium, "config", "config"),
	Entry("addition to an existing application is MEDIUM",
		ChangeSet{Resources: []ResourceChange{{Kind: "ConfigMap", Name: "cfg", Action: ActionAdd}}, ComponentsAdded: []string{"cache"}},
		RiskMedium, "addition", "component-added"),
	Entry("any deletion is HIGH",
		ChangeSet{Resources: []ResourceChange{{Kind: "Deployment", Name: "old", Action: ActionRemove}}, ComponentsRemoved: []string{"old"}},
		RiskHigh, "deletion", "component-removed"),
	Entry("immutable selector change is a replace and HIGH",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.selector.matchLabels.app", "a", "b"))}},
		RiskHigh, "replace"),
	Entry("placement change is HIGH",
		ChangeSet{PlacementChanged: true, Resources: []ResourceChange{modify("Deployment", "web", field("spec.replicas", 1, 2))}},
		RiskHigh, "placement-changed", "scaling"),
	Entry("security surface fields are HIGH",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.serviceAccountName", "default", "admin"))}},
		RiskHigh, "security-surface"),
	Entry("ConfigMap payload keys named like Pod fields are config, not security surface",
		ChangeSet{Resources: []ResourceChange{modify("ConfigMap", "cfg", field("data.tls.crt", "a", "b"), field("data.hostPort", "1", "2"), field("data.capabilities", "x", "y"))}},
		RiskMedium, "config", "config", "config"),
	Entry("a new ConfigMap whose payload keys are named like Pod fields stays LOW",
		ChangeSet{NewApplication: true, Resources: []ResourceChange{{Kind: "ConfigMap", Name: "cfg", Action: ActionAdd,
			examined: []FieldChange{field("data.tls.crt", nil, "a"), field("data.hostNetwork", nil, "true")}}}},
		RiskLow, "new-application"),
	Entry("Service exposed to the outside is HIGH",
		ChangeSet{Resources: []ResourceChange{{Kind: "Service", Name: "web", Action: ActionModify, Fields: []FieldChange{field("spec.type", "ClusterIP", "LoadBalancer")}}}},
		RiskHigh, "security-surface"),
	Entry("stateful change is HIGH",
		ChangeSet{Resources: []ResourceChange{{Kind: "StatefulSet", Name: "db", Action: ActionModify, Fields: []FieldChange{field("spec.replicas", 1, 3)}}}},
		RiskHigh, "stateful", "scaling"),
	Entry("removed gate is HIGH even with a LOW change",
		ChangeSet{GateRemoved: true, WorkflowChanged: true, Resources: []ResourceChange{modify("Deployment", "web", field("spec.replicas", 1, 2))}},
		RiskHigh, "gate-removed", "scaling"),
	Entry("unrecognised field is MEDIUM, never LOW",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.strategy.type", "RollingUpdate", "Recreate"))}},
		RiskMedium, "unclassified"),
	Entry("a truncated field list is judged on every differing leaf, not only the listed ones",
		ChangeSet{Resources: []ResourceChange{{Kind: "Deployment", Name: "web", Action: ActionModify, FieldsTruncated: true,
			Fields:   []FieldChange{field("metadata.labels.a", "1", "2")},
			examined: []FieldChange{field("metadata.labels.a", "1", "2"), field("spec.template.spec.containers[0].securityContext.privileged", false, true)}}}},
		RiskHigh, "config", "security-surface"),
	Entry("a truncated field list whose leaves are unknown is MEDIUM at least",
		ChangeSet{Resources: []ResourceChange{{Kind: "Deployment", Name: "web", Action: ActionModify, FieldsTruncated: true}}},
		RiskMedium, "unclassified"),
	Entry("policy change on an existing application is MEDIUM",
		ChangeSet{PoliciesChanged: []string{"override-env"}},
		RiskMedium, "policy-changed"),
	Entry("a workflow change on its own is MEDIUM, so direct mode shows it",
		ChangeSet{WorkflowChanged: true},
		RiskMedium, "workflow-changed"),
	Entry("a changed digest is MEDIUM, not a LOW tag bump",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.containers[0].image", "nginx@sha256:aaaa", "nginx@sha256:bbbb"))}},
		RiskMedium, "image-digest"),
	Entry("moving from a tag to a digest is MEDIUM",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.containers[0].image", "nginx:1.26", "nginx@sha256:bbbb"))}},
		RiskMedium, "image-digest"),
	Entry("a component change that renders the same objects is MEDIUM",
		ChangeSet{ComponentsChanged: []string{"web"}},
		RiskMedium, "component-spec"),
	Entry("a component change that renders differently is judged by its fields",
		ChangeSet{ComponentsChanged: []string{"web"}, Resources: []ResourceChange{{Component: "web", Kind: "Deployment", Name: "web", Action: ActionModify, Fields: []FieldChange{field("spec.template.spec.containers[0].image", "nginx:1.26", "nginx:1.27")}}}},
		RiskLow, "image-tag"),
	Entry("a sources change is MEDIUM",
		ChangeSet{SourcesChanged: true},
		RiskMedium, "sources-changed"),
	Entry("hostUsers is a security field",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.hostUsers", true, false))}},
		RiskHigh, "security-surface"),
	Entry("shareProcessNamespace is a security field",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.shareProcessNamespace", nil, true))}},
		RiskHigh, "security-surface"),
	Entry("hostPort is a security field, not port config",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.containers[0].ports[0].hostPort", nil, 8080))}},
		RiskHigh, "security-surface"),
	Entry("an ephemeral-storage limit is config, not stateful",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.spec.containers[0].resources.limits.ephemeral-storage", "1Gi", "2Gi"))}},
		RiskMedium, "config"),
	Entry("a ConfigMap key named like storage is config, not stateful",
		ChangeSet{Resources: []ResourceChange{changed("v1", "ConfigMap", field("data.storageBucket", "a", "b"))}},
		RiskMedium, "config"),
	Entry("a Job's success policy is immutable",
		ChangeSet{Resources: []ResourceChange{changed("batch/v1", "Job", field("spec.successPolicy.rules[0].succeededCount", nil, 2))}},
		RiskHigh, "replace"),
	Entry("a Job's scheduling configuration is immutable",
		ChangeSet{Resources: []ResourceChange{changed("batch/v1", "Job", field("spec.scheduling.schedulingConstraints.topology[0].key", nil, "zone"))}},
		RiskHigh, "replace"),
	Entry("a Job's gang minCount is the one mutable scheduling field",
		ChangeSet{Resources: []ResourceChange{changed("batch/v1", "Job", field("spec.scheduling.schedulingPolicy.gang.minCount", 2, 3))}},
		RiskMedium, "unclassified"),
	Entry("a volume claim's storage request is stateful",
		ChangeSet{Resources: []ResourceChange{changed("v1", "PersistentVolumeClaim", field("spec.resources.requests.storage", "1Gi", "2Gi"))}},
		RiskHigh, "stateful", "stateful"),
	Entry("a Service selector is mutable",
		ChangeSet{Resources: []ResourceChange{changed("v1", "Service", field("spec.selector.app", "a", "b"))}},
		RiskMedium, "unclassified"),
	Entry("a Service clusterIP is immutable",
		ChangeSet{Resources: []ResourceChange{changed("v1", "Service", field("spec.clusterIP", "10.0.0.1", "10.0.0.2"))}},
		RiskHigh, "replace"),
	Entry("a Job's parallelism is mutable",
		ChangeSet{Resources: []ResourceChange{changed("batch/v1", "Job", field("spec.parallelism", 1, 2))}},
		RiskMedium, "unclassified"),
	Entry("a Job's completions and pod template are immutable",
		ChangeSet{Resources: []ResourceChange{changed("batch/v1", "Job", field("spec.completions", 1, 2), field("spec.template.spec.containers[0].image", "a:1", "a:2"))}},
		RiskHigh, "replace", "replace"),
	Entry("a Job's selector is immutable",
		ChangeSet{Resources: []ResourceChange{changed("batch/v1", "Job", field("spec.selector.matchLabels.app", "a", "b"))}},
		RiskHigh, "replace"),
	Entry("a pod template label on a Deployment is a rollout, not a replace",
		ChangeSet{Resources: []ResourceChange{modify("Deployment", "web", field("spec.template.metadata.labels.team", nil, "a"))}},
		RiskMedium, "config"),
	Entry("a new LoadBalancer Service in an existing application is HIGH",
		ChangeSet{Resources: []ResourceChange{added("v1", "Service", field("spec.type", nil, "LoadBalancer"), field("spec.ports[0].port", nil, 80))}},
		RiskHigh, "addition", "security-surface"),
	Entry("a new application with a privileged Deployment is HIGH",
		ChangeSet{NewApplication: true, Resources: []ResourceChange{added("apps/v1", "Deployment", field("spec.template.spec.containers[0].securityContext.privileged", nil, true))}},
		RiskHigh, "new-application", "security-surface"),
	Entry("a new application with a hostPath volume is HIGH",
		ChangeSet{NewApplication: true, Resources: []ResourceChange{added("apps/v1", "Deployment", field("spec.template.spec.volumes[0].hostPath.path", nil, "/var/run"))}},
		RiskHigh, "new-application", "security-surface"),
	Entry("an added object's other leaves add no rules",
		ChangeSet{NewApplication: true, Resources: []ResourceChange{added("apps/v1", "Deployment", field("spec.selector.matchLabels.app", nil, "web"), field("spec.template.spec.containers[0].image", nil, "nginx:1.27"), field("spec.template.spec.containers[0].env[0].value", nil, "a"))}},
		RiskLow, "new-application"),
	Entry("no change is LOW with no rules",
		ChangeSet{},
		RiskLow),
)

var _ = Describe("change set", func() {
	obj := func(kind, name string, spec map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": kind,
			"metadata": map[string]any{"name": name, "namespace": "team-a", "labels": map[string]any{"app.oam.dev/appRevision": "x-v1"}},
			"spec":     spec,
		}}
	}

	It("diffs leaves, ignores revision bookkeeping and redacts secret-like leaves", func() {
		oldObj := obj("Deployment", "web", map[string]any{"replicas": int64(1), "template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"image": "nginx:1.26", "env": []any{map[string]any{"name": "TOKEN", "value": "a"}}}}}}})
		newObj := obj("Deployment", "web", map[string]any{"replicas": int64(2), "template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"image": "nginx:1.27", "env": []any{map[string]any{"name": "TOKEN", "value": "b"}}}}}}})
		newObj.SetLabels(map[string]string{"app.oam.dev/appRevision": "x-v2"})
		rc := compareObjects(oldObj, newObj)
		Expect(rc).NotTo(BeNil())
		Expect(rc.Action).To(Equal(ActionModify))
		paths := []string{}
		for _, f := range rc.Fields {
			paths = append(paths, f.Path)
		}
		Expect(paths).To(ConsistOf("spec.replicas", "spec.template.spec.containers[0].image", "spec.template.spec.containers[0].env[0].value"))
		for _, f := range rc.Fields {
			if f.Path == "spec.template.spec.containers[0].env[0].value" {
				Expect(f.From).To(Equal(redactedValue), "an env value named like a secret is never shown")
				Expect(f.To).To(Equal(redactedValue))
			}
		}
		Expect(compareObjects(oldObj, oldObj)).To(BeNil())
		Expect(compareObjects(nil, newObj).Action).To(Equal(ActionAdd))
		Expect(compareObjects(oldObj, nil).Action).To(Equal(ActionRemove))
	})

	It("counts builtin-apply-component as the deploy step a gate must precede", func() {
		app := func(steps ...string) *v1beta1.Application {
			wf := &v1beta1.Workflow{}
			for _, t := range steps {
				wf.Steps = append(wf.Steps, wfTypesv1alpha1.WorkflowStep{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: t, Type: t}})
			}
			return &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Workflow: wf}}
		}
		Expect(hasGate(app("builtin-apply-component", "suspend"))).To(BeFalse(), "a suspend after the deploy is not a gate")
		Expect(hasGate(app("suspend", "builtin-apply-component"))).To(BeTrue())
	})

	It("treats a step-group as the gate or the first deploy it contains", func() {
		group := func(subs ...string) wfTypesv1alpha1.WorkflowStep {
			g := wfTypesv1alpha1.WorkflowStep{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: "g", Type: "step-group"}}
			for _, t := range subs {
				g.SubSteps = append(g.SubSteps, wfTypesv1alpha1.WorkflowStepBase{Name: t, Type: t})
			}
			return g
		}
		app := func(steps ...wfTypesv1alpha1.WorkflowStep) *v1beta1.Application {
			return &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Workflow: &v1beta1.Workflow{Steps: steps}}}
		}
		gated := app(group("suspend"), stepsOf("deploy")[0])
		Expect(hasGate(gated)).To(BeTrue())
		Expect(hasGate(app(group("deploy"), stepsOf("suspend")[0]))).To(BeFalse(), "a group that deploys is the first deploy")
		Expect(hasGate(app(group("suspend", "deploy")))).To(BeFalse(), "sub-steps run side by side, so a suspend beside a deploy does not hold it")

		cs := buildChangeSet(&rendered{app: gated, objects: map[string]*unstructured.Unstructured{}}, &rendered{app: app(stepsOf("deploy")...), objects: map[string]*unstructured.Unstructured{}})
		Expect(cs.GateRemoved).To(BeTrue())
		Expect(classify(cs).Class).To(Equal(RiskHigh))
	})

	It("classifies every differing leaf of a resource whose listed fields were capped", func() {
		labels := func(v string) map[string]any {
			m := map[string]any{}
			for i := 0; i < maxFieldChanges+10; i++ {
				m[fmt.Sprintf("l%02d", i)] = v
			}
			return m
		}
		deployment := func(v string, privileged bool) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "web", "namespace": "team-a", "labels": labels(v)},
				"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
					"securityContext": map[string]any{"privileged": privileged}}}}}},
			}}
		}
		rc := compareObjects(deployment("a", false), deployment("b", true))
		Expect(rc.Fields).To(HaveLen(maxFieldChanges))
		Expect(rc.FieldsTruncated).To(BeTrue())
		Expect(toJSON(rc.Fields)).NotTo(ContainSubstring("privileged"), "the privileged flip sorts past the listed fields")
		r := classify(ChangeSet{Resources: []ResourceChange{*rc}})
		Expect(r.Class).To(Equal(RiskHigh))
		Expect(rulesOf(r)).To(ContainElement("security-surface"))
		Expect(rulesOf(r)).NotTo(ContainElement("unclassified"))
	})

	It("classifies the leaves of an added object", func() {
		svc := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Service",
			"metadata": map[string]any{"name": "web", "namespace": "team-a"},
			"spec":     map[string]any{"type": "LoadBalancer"},
		}}
		rc := compareObjects(nil, svc)
		Expect(rc.Fields).To(BeEmpty(), "an added object lists no fields")
		r := classify(ChangeSet{Resources: []ResourceChange{*rc}})
		Expect(r.Class).To(Equal(RiskHigh))
		Expect(rulesOf(r)).To(ConsistOf("addition", "security-surface"))
	})

	It("keys objects by API group so same-named kinds from two groups stay apart", func() {
		Expect(resourceKey("networking.k8s.io/v1", "Ingress", "team-a", "web")).NotTo(Equal(resourceKey("extensions/v1beta1", "Ingress", "team-a", "web")))
		Expect(resourceKey("apps/v1", "Deployment", "team-a", "web")).To(Equal(resourceKey("apps/v1beta2", "Deployment", "team-a", "web")), "a version bump is a change, not a removal")
	})

	It("never shows a Secret's payload, only that it changed", func() {
		secret := func(v string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "v1", "kind": "Secret",
				"metadata":   map[string]any{"name": "db", "namespace": "team-a"},
				"stringData": map[string]any{"url": v},
				"data":       map[string]any{"cert": v},
			}}
		}
		rc := compareObjects(secret("postgres://u:old@db"), secret("postgres://u:new@db"))
		Expect(rc).NotTo(BeNil())
		Expect(rc.Fields).To(HaveLen(2))
		for _, f := range rc.Fields {
			Expect(f.From).To(Equal(redactedValue), f.Path)
			Expect(f.To).To(Equal(redactedValue), f.Path)
		}
		shown := redactObject(secret("postgres://u:new@db").Object)
		Expect(shown).NotTo(HaveKey("data"))
		Expect(shown).NotTo(HaveKey("stringData"))
		Expect(shown).To(HaveKeyWithValue("stringDataKeys", ConsistOf("url")))
	})

	It("ignores controller bookkeeping and empty maps left behind", func() {
		base := obj("Deployment", "web", map[string]any{"replicas": int64(1)})
		base.SetAnnotations(map[string]string{"oam.dev/kubevela-version": "v1.11.0"})
		target := obj("Deployment", "web", map[string]any{"replicas": int64(1)})
		target.Object["metadata"].(map[string]any)["annotations"] = map[string]any{}
		Expect(compareObjects(base, target)).To(BeNil())

		base.SetAnnotations(map[string]string{"mcp.oam.dev/diff-token": "sha256:x", "mcp.oam.dev/risk": "LOW"})
		Expect(compareObjects(base, target)).To(BeNil(), "server records copied onto rendered objects are not a change")
	})

	It("detects a removed approval gate and placement changes", func() {
		gated := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Workflow: &v1beta1.Workflow{Steps: stepsOf("suspend", "deploy")}}}
		open := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Workflow: &v1beta1.Workflow{Steps: stepsOf("deploy", "suspend")}}}
		Expect(hasGate(gated)).To(BeTrue())
		Expect(hasGate(open)).To(BeFalse(), "a suspend after the first deploy is not a gate")
		Expect(hasGate(&v1beta1.Application{})).To(BeFalse())

		a := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{Name: "t", Type: "topology", Properties: raw(`{"clusters":["local"]}`)}}}}
		b := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{Name: "t", Type: "topology", Properties: raw(`{"clusters":["prod"]}`)}}}}
		Expect(placementChanged(a, b)).To(BeTrue())
		Expect(placementChanged(a, a)).To(BeFalse())
		Expect(policiesChanged(a, b)).To(Equal([]string{"t"}))

		cs := buildChangeSet(&rendered{app: gated, objects: map[string]*unstructured.Unstructured{}}, &rendered{app: open, objects: map[string]*unstructured.Unstructured{}})
		Expect(cs.GateRemoved).To(BeTrue())
		Expect(cs.WorkflowChanged).To(BeTrue())
		Expect(cs.NewApplication).To(BeFalse())
	})

	It("names added and removed components", func() {
		a := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{{Name: "web"}, {Name: "old"}}}}
		b := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{{Name: "web"}, {Name: "cache"}}}}
		added, removed := componentDelta(a, b)
		Expect(added).To(Equal([]string{"cache"}))
		Expect(removed).To(Equal([]string{"old"}))
	})

	It("compares image references by repository", func() {
		Expect(sameRepository("nginx:1.26", "nginx:1.27")).To(BeTrue())
		Expect(sameRepository("ghcr.io/a/app:1", "ghcr.io/a/app@sha256:abc")).To(BeTrue())
		Expect(sameRepository("localhost:5000/app:1", "localhost:5000/app:2")).To(BeTrue())
		Expect(sameRepository("ghcr.io/a/app:1", "docker.io/a/app:1")).To(BeFalse())
	})
})

var _ = Describe("delegating API groups", func() {
	It("scores Terraform Configurations as objects another controller deploys", func() {
		Expect(delegatesDeploy("terraform.core.oam.dev/v1beta2", "Configuration")).To(BeTrue())
	})

	It("scores Argo CD Applications and ApplicationSets, but not Argo Rollouts, as delegating", func() {
		Expect(delegatesDeploy("argoproj.io/v1alpha1", "Application")).To(BeTrue())
		Expect(delegatesDeploy("argoproj.io/v1alpha1", "ApplicationSet")).To(BeTrue())
		Expect(delegatesDeploy("argoproj.io/v1alpha1", "Rollout")).To(BeFalse())
		Expect(delegatesDeploy("apps/v1", "Deployment")).To(BeFalse())
	})

	It("scores OCM ManifestWorks and Karmada propagation policies as delegating", func() {
		Expect(delegatesDeploy("work.open-cluster-management.io/v1", "ManifestWork")).To(BeTrue())
		Expect(delegatesDeploy("policy.karmada.io/v1alpha1", "PropagationPolicy")).To(BeTrue())
		Expect(delegatesDeploy("policy.karmada.io/v1alpha1", "ClusterPropagationPolicy")).To(BeTrue())
	})
})

var _ = Describe("Argo Rollouts that refer to a workload", func() {
	rollout := func(spec map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
			"metadata": map[string]any{"name": "web", "namespace": "team-a"}, "spec": spec}}
	}
	rules := func(oldObj, newObj *unstructured.Unstructured) string {
		rc := compareObjects(oldObj, newObj)
		Expect(rc).NotTo(BeNil())
		return toJSON(classify(ChangeSet{Resources: []ResourceChange{*rc}}).Rules)
	}

	It("scores a Rollout that takes over an existing Deployment as delegating", func() {
		ref := map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web"}
		Expect(rules(nil, rollout(map[string]any{"workloadRef": ref}))).To(ContainSubstring("delegated-deploy"))
		Expect(rules(rollout(map[string]any{"workloadRef": ref, "replicas": int64(1)}), rollout(map[string]any{"workloadRef": ref, "replicas": int64(2)}))).To(ContainSubstring("delegated-deploy"))
	})

	It("does not score a Rollout with its own pod template as delegating", func() {
		tmpl := map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "web", "image": "nginx:1.27"}}}}
		Expect(rules(nil, rollout(map[string]any{"template": tmpl}))).NotTo(ContainSubstring("delegated-deploy"))
	})
})
