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

package addon

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// RenderedFacts are the cluster facts an addon's templates rendered with,
// recorded on its Application; an unknown version or gate list is left out.
type RenderedFacts struct {
	Namespace         string          `json:"namespace"`
	KubernetesVersion string          `json:"kubernetesVersion,omitempty"`
	VelaVersion       string          `json:"velaVersion,omitempty"`
	FeatureGates      map[string]bool `json:"featureGates,omitempty"`
}

// renderedFactsOf are the facts pkg renders with.
func renderedFactsOf(pkg *InstallPackage) RenderedFacts {
	f := RenderedFacts{Namespace: pkg.installNamespace()}
	if pkg.Hub != nil {
		f.KubernetesVersion, f.VelaVersion, f.FeatureGates = pkg.Hub.KubernetesVersion, pkg.Hub.VelaVersion, pkg.Hub.FeatureGates
	}
	return f
}

// recordRenderedFacts writes the facts pkg renders with onto app.
func recordRenderedFacts(app *v1beta1.Application, pkg *InstallPackage) error {
	b, err := json.Marshal(renderedFactsOf(pkg))
	if err != nil {
		return fmt.Errorf("record the facts addon %s renders with: %w", pkg.Name, err)
	}
	if app.Annotations == nil {
		app.Annotations = map[string]string{}
	}
	app.Annotations[oam.AnnotationAddonRenderedWith] = string(b)
	return nil
}

// ReadRenderedFacts reads the facts recorded on an addon Application; nil
// when it has none, as one rendered before they were recorded does.
func ReadRenderedFacts(app *v1beta1.Application) (*RenderedFacts, error) {
	raw := app.GetAnnotations()[oam.AnnotationAddonRenderedWith]
	if raw == "" {
		return nil, nil
	}
	f := &RenderedFacts{}
	if err := json.Unmarshal([]byte(raw), f); err != nil {
		return nil, fmt.Errorf("application %s: annotation %s: %w", app.Name, oam.AnnotationAddonRenderedWith, err)
	}
	return f, nil
}

// DriftInputs are what an addon's recorded facts are compared against: the
// hub now.
type DriftInputs struct {
	Hub HubReader
}

// RenderDrift is how the hub has changed since an addon last rendered. A
// scenario reads only parameters, so a change to the hub re-renders the
// templates and leaves the plan as it is.
type RenderDrift struct {
	Changes []FactChange `json:"changes"`
	// Unmet is the requirements the hub no longer meets, which fail the
	// next render.
	Unmet string `json:"unmet,omitempty"`
	// AppliesAt is when the addon next renders against the hub.
	AppliesAt []RenderTrigger `json:"appliesAt"`
}

// RenderTriggerKind is a change that renders an addon again.
type RenderTriggerKind string

const (
	// TriggerAddonUpgrade is the next upgrade of the addon itself.
	TriggerAddonUpgrade RenderTriggerKind = "AddonUpgrade"
	// TriggerAddonEnableChangedParameters is the next enable of the addon
	// with parameters other than its current ones.
	TriggerAddonEnableChangedParameters RenderTriggerKind = "AddonEnableChangedParameters"
	// TriggerComponentChange is the next change to the addon component of
	// the Application that installs the addon.
	TriggerComponentChange RenderTriggerKind = "ComponentChange"
	// TriggerApplicationRestart is a restart of that Application's workflow.
	TriggerApplicationRestart RenderTriggerKind = "ApplicationRestart"
	// TriggerDefinitionChange is the next change to a definition that
	// Application uses, which reruns it since it follows definition changes
	// (util.IsAutoUpdate).
	TriggerDefinitionChange RenderTriggerKind = "DefinitionChange"
)

// RenderTrigger is one change that renders the addon again, against the
// hub as it is then.
type RenderTrigger struct {
	Kind RenderTriggerKind `json:"kind"`
	// Application is the Application whose addon component installs the
	// addon; nil for an addon the CLI installed.
	Application *ApplicationRef `json:"application,omitempty"`
}

// ApplicationRef names an Application.
type ApplicationRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// FactChange is one fact as it was rendered with and as it is now.
type FactChange struct {
	Fact string `json:"fact"`
	From string `json:"from"`
	To   string `json:"to"`
}

func (c FactChange) String() string {
	return c.Fact + " " + c.From + " -> " + c.To
}

const unknownFact = "unknown"

// CheckRenderDrift compares the facts app, an addon Application, rendered
// with against in.Hub. It is nil when nothing has changed or app records no
// facts.
func CheckRenderDrift(ctx context.Context, cli client.Client, app *v1beta1.Application, in DriftInputs) (*RenderDrift, error) {
	recorded, err := ReadRenderedFacts(app)
	if err != nil || recorded == nil {
		return nil, err
	}
	plan, err := ReadPlan(app)
	if err != nil {
		return nil, err
	}
	cluster, facts, err := in.Hub()
	if err != nil {
		return nil, err
	}
	now := RenderedFacts{Namespace: app.Namespace, KubernetesVersion: cluster.KubernetesVersion.GitVersion, VelaVersion: cluster.VelaVersion,
		FeatureGates: facts.FeatureGates}
	changes := compareFacts(*recorded, now)
	if len(changes) == 0 {
		return nil, nil
	}
	d := &RenderDrift{Changes: changes}
	name := app.GetLabels()[oam.LabelAddonName]
	if plan != nil {
		if err := CheckPlannedRequirements(&InstallPackage{Meta: Meta{Name: name}}, plan, facts); err != nil {
			d.Unmet = err.Error()
		}
	}
	if d.AppliesAt, err = appliesAt(ctx, cli, app, name); err != nil {
		return nil, err
	}
	return d, nil
}

// compareFacts lists the facts that differ between was and now, in a fixed
// order: versions, namespace, then feature gates.
func compareFacts(was, now RenderedFacts) []FactChange {
	var out []FactChange
	add := func(fact, from, to string) {
		if from == "" {
			from = unknownFact
		}
		if to == "" {
			to = unknownFact
		}
		if from != to {
			out = append(out, FactChange{Fact: fact, From: from, To: to})
		}
	}
	add("kubernetes", was.KubernetesVersion, now.KubernetesVersion)
	add("vela", was.VelaVersion, now.VelaVersion)
	add("namespace", was.Namespace, now.Namespace)
	switch {
	case was.FeatureGates == nil && now.FeatureGates == nil:
	case was.FeatureGates == nil:
		add("featureGates", unknownFact, "known")
	case now.FeatureGates == nil:
		add("featureGates", "known", unknownFact)
	default:
		for _, g := range sortedKeys(unionKeys(was.FeatureGates, now.FeatureGates)) {
			add("featureGates."+g, boolFact(was.FeatureGates, g), boolFact(now.FeatureGates, g))
		}
	}
	return out
}

func boolFact(m map[string]bool, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	return strconv.FormatBool(v)
}

func unionKeys(a, b map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// appliesAt is when the addon next renders against the hub: at a change
// the CLI makes, or, for an addon an Application's addon component
// installs, at that Application's next workflow run.
func appliesAt(ctx context.Context, cli client.Client, app *v1beta1.Application, name string) ([]RenderTrigger, error) {
	ownerName, ownerNamespace := app.GetLabels()[oam.LabelAppName], app.GetLabels()[oam.LabelAppNamespace]
	if ownerName == "" || (ownerName == app.Name && ownerNamespace == app.Namespace) {
		return []RenderTrigger{{Kind: TriggerAddonUpgrade}, {Kind: TriggerAddonEnableChangedParameters}}, nil
	}
	ref := &ApplicationRef{Namespace: ownerNamespace, Name: ownerName}
	out := []RenderTrigger{
		{Kind: TriggerComponentChange, Application: ref},
		{Kind: TriggerApplicationRestart, Application: ref},
	}
	o := &v1beta1.Application{}
	err := cli.Get(ctx, client.ObjectKey{Namespace: ownerNamespace, Name: ownerName}, o)
	switch {
	case apierrors.IsNotFound(err):
		return out, nil
	case err != nil:
		return nil, fmt.Errorf("read Application %s/%s, which installs addon %s: %w", ownerNamespace, ownerName, name, err)
	}
	if util.IsAutoUpdate(o.GetAnnotations()) {
		out = append(out, RenderTrigger{Kind: TriggerDefinitionChange, Application: ref})
	}
	return out, nil
}

// PlanDiff is what one plan turns on or adds that another did not, and
// what it turns off or leaves out.
type PlanDiff struct {
	ScenariosOn         []string `json:"scenariosOn,omitempty"`
	ScenariosOff        []string `json:"scenariosOff,omitempty"`
	DefinitionsAdded    []string `json:"definitionsAdded,omitempty"`
	DefinitionsLeftOut  []string `json:"definitionsLeftOut,omitempty"`
	DependenciesAdded   []string `json:"dependenciesAdded,omitempty"`
	DependenciesLeftOut []string `json:"dependenciesLeftOut,omitempty"`
	// CrateLinesAdded and CrateLinesLeftOut are <crate>/<line>.
	CrateLinesAdded   []string `json:"crateLinesAdded,omitempty"`
	CrateLinesLeftOut []string `json:"crateLinesLeftOut,omitempty"`
}

// DiffPlans is what planned changes from recorded; a nil plan selects
// nothing.
func DiffPlans(recorded, planned *Plan) PlanDiff {
	if recorded == nil {
		recorded = &Plan{}
	}
	if planned == nil {
		planned = &Plan{}
	}
	var d PlanDiff
	d.ScenariosOn, d.ScenariosOff = onOff(recorded.Scenarios, planned.Scenarios)
	d.DefinitionsAdded, d.DefinitionsLeftOut = onOff(recorded.Definitions, planned.Definitions)
	d.DependenciesAdded, d.DependenciesLeftOut = onOff(dependencySet(recorded), dependencySet(planned))
	d.CrateLinesAdded, d.CrateLinesLeftOut = onOff(crateLineSet(recorded), crateLineSet(planned))
	return d
}

// onOff lists the keys on in planned and not in recorded, and the reverse.
func onOff(recorded, planned map[string]bool) (on, off []string) {
	for _, k := range sortedKeys(unionKeys(recorded, planned)) {
		switch {
		case planned[k] && !recorded[k]:
			on = append(on, k)
		case recorded[k] && !planned[k]:
			off = append(off, k)
		}
	}
	return on, off
}

func dependencySet(p *Plan) map[string]bool {
	out := map[string]bool{}
	for _, d := range p.Dependencies {
		out[d.String()] = true
	}
	return out
}

func crateLineSet(p *Plan) map[string]bool {
	out := map[string]bool{}
	for c, cp := range p.Crates {
		for l, on := range cp.Lines {
			out[c+"/"+l] = on
		}
	}
	return out
}

// Empty reports a difference that changes nothing.
func (d PlanDiff) Empty() bool {
	return len(d.Lines()) == 0
}

// Lines describes the difference one change a line.
func (d PlanDiff) Lines() []string {
	var out []string
	add := func(format string, items []string) {
		for _, i := range items {
			out = append(out, fmt.Sprintf(format, i))
		}
	}
	add("scenario %s turns on", d.ScenariosOn)
	add("scenario %s turns off", d.ScenariosOff)
	add("definition %s is added", d.DefinitionsAdded)
	add("definition %s is left out", d.DefinitionsLeftOut)
	add("dependency %s is added", d.DependenciesAdded)
	add("dependency %s is left out", d.DependenciesLeftOut)
	add("crate line %s is added", d.CrateLinesAdded)
	add("crate line %s is left out", d.CrateLinesLeftOut)
	return out
}

// RenderChange is what a render changes from the addon Application it
// replaces: the facts that differ, and the plan difference.
type RenderChange struct {
	Facts []FactChange
	Plan  PlanDiff
}

// DescribeRenderChange is what rendered changes from installed; nil when
// installed records nothing to compare.
func DescribeRenderChange(installed, rendered *v1beta1.Application) (*RenderChange, error) {
	wasFacts, err := ReadRenderedFacts(installed)
	if err != nil {
		return nil, err
	}
	nowFacts, err := ReadRenderedFacts(rendered)
	if err != nil {
		return nil, err
	}
	wasPlan, err := ReadPlan(installed)
	if err != nil {
		return nil, err
	}
	nowPlan, err := ReadPlan(rendered)
	if err != nil {
		return nil, err
	}
	if wasFacts == nil && wasPlan == nil {
		return nil, nil
	}
	c := &RenderChange{Plan: DiffPlans(wasPlan, nowPlan)}
	if wasFacts != nil && nowFacts != nil {
		c.Facts = compareFacts(*wasFacts, *nowFacts)
	}
	return c, nil
}

// Lines describes the change one fact or plan change a line, saying the
// plan is unaffected when only facts change; empty when nothing does.
func (c *RenderChange) Lines() []string {
	var out []string
	for _, f := range c.Facts {
		out = append(out, f.String())
	}
	plan := c.Plan.Lines()
	if len(out) > 0 && len(plan) == 0 {
		return append(out, "the plan is unaffected")
	}
	return append(out, plan...)
}
