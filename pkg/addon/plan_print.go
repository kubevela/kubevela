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
	"strings"

	"github.com/oam-dev/kubevela/pkg/oam"
)

// PlanView is what a printed plan says beyond the plan itself.
type PlanView struct {
	// Conditions name scenarios by label and say why each entry applies;
	// nil names scenarios as the plan records them.
	Conditions *Conditions
	// Checked marks each requirement met.
	Checked bool
	// Dependencies is what the enable does with each dependency, by name.
	Dependencies map[string]string
}

// DescribePlan is plan as the CLI prints it: a title, then a row per heading
// with something to say, the headings padded to one width.
func DescribePlan(p *Plan, v PlanView) []string {
	var rows [][2]string
	add := func(heading, text string) {
		if text != "" {
			rows = append(rows, [2]string{heading, text})
		}
	}
	add("Scenarios", describeScenarios(p, v))
	add("Requirements", describeRequirements(p, v))
	add("Dependencies", describeDependencies(p, v))
	for i, name := range sortedKeys(p.Crates) {
		heading := ""
		if i == 0 {
			heading = "Crates"
		}
		add(heading, describeCrate(p, v, name))
	}
	add("Definitions", describeDefinitions(p))
	for i, d := range describeDeprecated(p) {
		heading := ""
		if i == 0 {
			heading = "Deprecated"
		}
		add(heading, d)
	}
	width := 0
	for _, r := range rows {
		width = max(width, len(r[0]))
	}
	out := []string{fmt.Sprintf("Plan for %s %s", p.Addon, p.Version)}
	for _, r := range rows {
		out = append(out, fmt.Sprintf("  %-*s  %s", width, r[0], r[1]))
	}
	return out
}

// why names the scenarios an entry applies in, in brackets, by each one's
// title (a hidden scenario's qualifier says what it adds to its entries),
// else its name; empty for an entry that always applies.
func (v PlanView) why(scenarios []string) string {
	if len(scenarios) == 0 {
		return ""
	}
	titles := make([]string, 0, len(scenarios))
	for _, name := range scenarios {
		title := ""
		if v.Conditions != nil {
			title = v.Conditions.Scenarios[name].Title()
		}
		if title == "" {
			title = name
		}
		titles = append(titles, title)
	}
	return " (" + strings.Join(titles, " or ") + ")"
}

func describeScenarios(p *Plan, v PlanView) string {
	var on, off []string
	for _, name := range sortedKeys(p.Scenarios) {
		if !p.Scenarios[name] {
			off = append(off, name)
			continue
		}
		label := ""
		if v.Conditions != nil {
			label = v.Conditions.Scenarios[name].Title()
		}
		if label != "" {
			name += " (" + label + ")"
		}
		on = append(on, name)
	}
	return onAndOff(on, off, "none hold", "not")
}

func describeRequirements(p *Plan, v PlanView) string {
	var out []string
	for _, r := range p.Requirements {
		var parts []string
		if r.Vela != "" || r.Kubernetes != "" {
			parts = append(parts, versionsOf(r))
		}
		if len(r.FeatureGates) > 0 {
			parts = append(parts, "feature gates "+strings.Join(r.FeatureGates, " "))
		}
		text := strings.Join(parts, ", ") + v.why(r.Scenarios)
		if v.Checked {
			text += " ok"
		}
		out = append(out, text)
	}
	return strings.Join(out, ", ")
}

func describeDependencies(p *Plan, v PlanView) string {
	var out []string
	for _, d := range p.Dependencies {
		text := d.String() + v.why(d.Scenarios)
		if state := v.Dependencies[d.Name]; state != "" {
			text += " " + state
		}
		out = append(out, text)
	}
	return strings.Join(out, ", ")
}

// describeCrate is one crate's row: its lines, then its parameters.
func describeCrate(p *Plan, v PlanView, name string) string {
	var parts []string
	if lines := describeCrateLines(p, v, name); lines != "" {
		parts = append(parts, lines)
	}
	if params := describeCrateParameters(p.Crates[name].Parameters); params != "" {
		parts = append(parts, params)
	}
	if len(parts) == 0 {
		return ""
	}
	return name + ": " + strings.Join(parts, "; ")
}

// describeCrateParameters is a crate's parameters as name=value, a value
// that is not a string as JSON.
func describeCrateParameters(params map[string]any) string {
	if len(params) == 0 {
		return ""
	}
	var out []string
	for _, k := range sortedKeys(params) {
		val, ok := params[k].(string)
		if !ok {
			b, err := json.Marshal(params[k])
			if err != nil {
				val = fmt.Sprint(params[k])
			} else {
				val = string(b)
			}
		}
		out = append(out, k+"="+val)
	}
	return "parameters " + strings.Join(out, ", ")
}

// describeCrateLines names the lines of one crate the plan selects, each
// with why, and those it does not.
func describeCrateLines(p *Plan, v PlanView, name string) string {
	lines := p.Crates[name].Lines
	if len(lines) == 0 {
		return ""
	}
	var on, off []string
	for _, line := range sortedKeys(lines) {
		if !lines[line] {
			off = append(off, line)
			continue
		}
		var scenarios []string
		if v.Conditions != nil {
			for _, l := range v.Conditions.Crates[name].Lines {
				if l.APIVersion == line {
					scenarios = append(scenarios, l.Scenarios...)
				}
			}
		}
		on = append(on, line+v.why(scenarios))
	}
	var text string
	switch len(on) {
	case 0:
		text = "no line"
	case 1:
		text += "line " + on[0]
	default:
		text += "lines " + strings.Join(on, ", ")
	}
	if len(off) > 0 {
		text += "; " + strings.Join(off, ", ") + " not selected"
	}
	return text
}

func describeDefinitions(p *Plan) string {
	if len(p.Definitions) == 0 {
		return ""
	}
	var on, off []string
	for _, name := range sortedKeys(p.Definitions) {
		if p.Definitions[name] {
			on = append(on, name)
		} else {
			off = append(off, name)
		}
	}
	if len(off) == 0 {
		return "all apply"
	}
	verb := " apply"
	if len(on) == 1 {
		verb = " applies"
	}
	if len(on) == 0 {
		return "none apply; left out: " + strings.Join(off, ", ")
	}
	return strings.Join(on, ", ") + verb + "; left out: " + strings.Join(off, ", ")
}

// describeDeprecated names each crate line and member the plan keeps while
// Applications use them.
func describeDeprecated(p *Plan) []string {
	var out []string
	for _, name := range sortedKeys(p.Crates) {
		cp := p.Crates[name]
		kept := map[string]string{}
		for line, by := range cp.DeprecatedLines {
			kept[line] = by
		}
		for member, by := range cp.DeprecatedDefinitions {
			kept[member] = by
		}
		for _, k := range sortedKeys(kept) {
			out = append(out, fmt.Sprintf("%s/%s kept while in use, left out by %s", name, k, oam.DefinitionLifecycle{By: kept[k]}.ByText()))
		}
	}
	return out
}

// onAndOff joins what is on, then what is off after label; none stands for
// an empty on.
func onAndOff(on, off []string, none, label string) string {
	if len(on) == 0 && len(off) == 0 {
		return ""
	}
	text := none
	if len(on) > 0 {
		text = strings.Join(on, ", ")
	}
	if len(off) > 0 {
		text += "; " + label + ": " + strings.Join(off, ", ")
	}
	return text
}

// writePlan writes the plan to the dry-run output as YAML comments, so the
// objects after it still apply as they are.
func (h *Installer) writePlan(ctx context.Context, addon *InstallPackage) error {
	v := PlanView{Conditions: addon.Conditions, Checked: !h.skipVersionValidate}
	if h.cli != nil {
		var err error
		if v.Dependencies, err = h.dependencyStates(ctx, addon.Plan); err != nil {
			return err
		}
	}
	for _, l := range DescribePlan(addon.Plan, v) {
		h.dryRunBuff.WriteString("# " + l + "\n")
	}
	for _, l := range h.leftBehind {
		h.dryRunBuff.WriteString("# Note: " + l + "\n")
	}
	return nil
}

// dependencyStates says, by name, whether each dependency of plan is
// enabled, and at which version, or will be installed.
func (h *Installer) dependencyStates(ctx context.Context, plan *Plan) (map[string]string, error) {
	out := map[string]string{}
	for _, d := range plan.Dependencies {
		status, err := GetAddonStatus(ctx, h.cli, d.Name)
		if err != nil {
			return nil, fmt.Errorf("addon %s: check dependency %s: %w", plan.Addon, d.Name, err)
		}
		if status.AddonPhase == "enabled" {
			out[d.Name] = "enabled " + status.InstalledVersion
		} else {
			out[d.Name] = "will install"
		}
	}
	return out, nil
}
