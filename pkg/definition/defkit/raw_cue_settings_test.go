/*
Copyright 2025 The KubeVela Authors.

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

package defkit_test

import (
	"encoding/json"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/pkg/definition"
	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

const rawComponentCUE = `"old-name": {
	type: "component"
	description: "raw component"
	attributes: workload: definition: {
		apiVersion: "apps/v1"
		kind:       "Deployment"
	}
}
template: {
	output: {
		apiVersion: "apps/v1"
		kind:       "Deployment"
	}
	parameter: {}
}
`

const rawTraitCUE = `"old-name": {
	type: "trait"
	description: "raw trait"
	attributes: appliesToWorkloads: ["deployments.apps"]
}
template: {
	patch: metadata: labels: x: "y"
	parameter: {}
}
`

const rawPolicyCUE = `"old-name": {
	type: "policy"
	description: "raw policy"
	attributes: {}
}
template: {
	parameter: {}
}
`

const rawStepCUE = `"old-name": {
	type: "workflow-step"
	description: "raw step"
	attributes: {}
}
template: {
	parameter: {}
}
`

// applySpec converts ToCue output the way `vela def apply` and
// `vela def apply-module` do, and returns the spec as JSON-like data.
func applySpec(t *testing.T, cueStr string) map[string]any {
	t.Helper()
	def := definition.Definition{}
	if err := def.FromCUEString(cueStr, nil); err != nil {
		t.Fatalf("FromCUEString: %v\n%s", err, cueStr)
	}
	spec, _ := def.Object["spec"].(map[string]any)
	bs, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(bs, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantRestrictions(t *testing.T, spec map[string]any, quota bool) {
	t.Helper()
	r, ok := spec["restrictions"].(map[string]any)
	if !ok {
		t.Fatalf("spec.restrictions missing: %v", spec)
	}
	ns, _ := json.Marshal(r["namespaces"])
	if string(ns) != `["team-a"]` {
		t.Errorf("restrictions.namespaces = %s, want [\"team-a\"]", ns)
	}
	sel, _ := json.Marshal(r["namespaceSelector"])
	if string(sel) != `{"matchLabels":{"tier":"gold"}}` {
		t.Errorf("restrictions.namespaceSelector = %s", sel)
	}
	q, _ := json.Marshal(r["quota"])
	if quota && string(q) != `[{"limit":3}]` {
		t.Errorf("restrictions.quota = %s", q)
	}
}

var gold = metav1.LabelSelector{MatchLabels: map[string]string{"tier": "gold"}}

func TestRawCUEComponentKeepsBuilderSettings(t *testing.T) {
	parent := defkit.NewComponent("base")
	c := defkit.NewComponent("web").RawCUE(rawComponentCUE).
		RestrictNamespaces("team-a").RestrictNamespaceSelector(&gold).
		Quota(defkit.DefaultQuota().Limit(3)).
		Version("1.2.0").Abstract().Extends(parent)
	cueStr := c.ToCue()
	if !strings.Contains(cueStr, `"web":`) && !strings.HasPrefix(cueStr, "web:") {
		t.Fatalf("name not rewritten:\n%s", cueStr)
	}
	spec := applySpec(t, cueStr)
	wantRestrictions(t, spec, true)
	if spec["version"] != "1.2.0" {
		t.Errorf("version = %v", spec["version"])
	}
	if spec["abstract"] != true {
		t.Errorf("abstract = %v", spec["abstract"])
	}
	if spec["extends"] != "base" {
		t.Errorf("extends = %v", spec["extends"])
	}
	if spec["workload"] == nil {
		t.Errorf("raw workload lost: %v", spec)
	}
}

func TestRawCUETraitKeepsBuilderSettings(t *testing.T) {
	tr := defkit.NewTrait("labels").RawCUE(rawTraitCUE).
		RestrictNamespaces("team-a").RestrictNamespaceSelector(&gold).
		Quota(defkit.DefaultQuota().Limit(3)).Version("2.0.0").Abstract()
	spec := applySpec(t, tr.ToCue())
	wantRestrictions(t, spec, true)
	if spec["version"] != "2.0.0" || spec["abstract"] != true {
		t.Errorf("spec = %v", spec)
	}
	if apl, _ := json.Marshal(spec["appliesToWorkloads"]); string(apl) != `["deployments.apps"]` {
		t.Errorf("raw appliesToWorkloads lost: %s", apl)
	}
}

func TestRawCUEPolicyKeepsBuilderSettings(t *testing.T) {
	p := defkit.NewPolicy("guard").RawCUE(rawPolicyCUE).
		RestrictNamespaces("team-a").RestrictNamespaceSelector(&gold).
		Version("1.0.0").
		Global().Priority(5).ManageHealthCheck()
	spec := applySpec(t, p.ToCue())
	wantRestrictions(t, spec, false)
	if spec["version"] != "1.0.0" || spec["scope"] != "Application" || spec["global"] != true ||
		spec["priority"] != float64(5) || spec["manageHealthCheck"] != true {
		t.Errorf("spec = %v", spec)
	}
}

func TestRawCUEWorkflowStepKeepsBuilderSettings(t *testing.T) {
	w := defkit.NewWorkflowStep("deploy-x").RawCUE(rawStepCUE).
		RestrictNamespaces("team-a").RestrictNamespaceSelector(&gold).
		Version("3.1.0")
	spec := applySpec(t, w.ToCue())
	wantRestrictions(t, spec, false)
	if spec["version"] != "3.1.0" {
		t.Errorf("version = %v", spec["version"])
	}
}

func TestRawCUEWithoutBuilderSettingsIsUnchanged(t *testing.T) {
	c := defkit.NewComponent("web").RawCUE(rawComponentCUE)
	want := strings.Replace(rawComponentCUE, `"old-name"`, `"web"`, 1)
	if got := c.ToCue(); got != want {
		t.Errorf("ToCue changed raw CUE without builder settings:\n%s", got)
	}
}

func TestRawCUESameValueIsAccepted(t *testing.T) {
	raw := strings.Replace(rawStepCUE, "attributes: {}", `attributes: {
		version: "3.1.0"
		restrictions: namespaces: ["team-a"]
	}`, 1)
	w := defkit.NewWorkflowStep("deploy-x").RawCUE(raw).RestrictNamespaces("team-a").Version("3.1.0")
	spec := applySpec(t, w.ToCue())
	if spec["version"] != "3.1.0" {
		t.Errorf("version = %v", spec["version"])
	}
	if ns, _ := json.Marshal(spec["restrictions"].(map[string]any)["namespaces"]); string(ns) != `["team-a"]` {
		t.Errorf("namespaces = %s", ns)
	}
}

func expectPanic(t *testing.T, contains string, f func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected a panic mentioning %q", contains)
		}
		if msg, _ := r.(string); !strings.Contains(msg, contains) {
			if err, ok := r.(error); !ok || !strings.Contains(err.Error(), contains) {
				t.Fatalf("panic %v does not mention %q", r, contains)
			}
		}
	}()
	f()
}

func TestRawCUEConflictingValueFailsLoudly(t *testing.T) {
	raw := strings.Replace(rawStepCUE, "attributes: {}", `attributes: restrictions: namespaces: ["other"]`, 1)
	w := defkit.NewWorkflowStep("deploy-x").RawCUE(raw).RestrictNamespaces("team-a")
	expectPanic(t, "restrictions", func() { _ = w.ToCue() })
	expectPanic(t, "restrictions", func() { defkit.Register(w) })
	defkit.Clear()

	rawPolicy := strings.Replace(rawPolicyCUE, "attributes: {}", `attributes: priority: 1`, 1)
	p := defkit.NewPolicy("guard").RawCUE(rawPolicy).Global().Priority(5)
	expectPanic(t, "priority", func() { _ = p.ToCue() })

	rawComp := strings.Replace(rawComponentCUE, `description: "raw component"`, `description: "raw component"
	abstract: false`, 1)
	c := defkit.NewComponent("web").RawCUE(rawComp).Abstract()
	expectPanic(t, "abstract", func() { _ = c.ToCue() })
}

// A helper struct (a CUE definition or hidden field) written before the
// definition header must not receive the builder settings.
func TestRawCUEHelperBeforeHeaderIsNotTheHeader(t *testing.T) {
	for _, helper := range []string{"#Helper: {a: string}\n", "_helper: {a: \"x\"}\n"} {
		raw := helper + rawTraitCUE
		cueStr := defkit.NewTrait("labels").RawCUE(raw).
			RestrictNamespaces("team-a").RestrictNamespaceSelector(&gold).ToCue()
		spec := applySpec(t, cueStr)
		wantRestrictions(t, spec, false)
		if strings.Contains(strings.SplitN(cueStr, "\n", 2)[0], "restrictions") {
			t.Errorf("settings injected into the helper:\n%s", cueStr)
		}
	}
}
