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

package crate

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"cuelang.org/go/cue"

	"github.com/oam-dev/kubevela/pkg/cue/condition"
)

// ConditionImports are the packages a crate's enabled may import. vela/kube
// is the read-only set the condition compiler serves.
var ConditionImports = []string{"vela/kube"}

// Version is a version as a condition reads it.
type Version struct {
	Major      int    `json:"major"`
	Minor      int    `json:"minor"`
	GitVersion string `json:"gitVersion"`
}

// Cluster is what a condition reads as context.cluster.
type Cluster struct {
	KubernetesVersion Version `json:"kubernetesVersion"`
	VelaVersion       string  `json:"velaVersion"`
}

// Install is what the installer brings to Decide: values for the crate's
// parameters, its line selection and where it installs.
type Install struct {
	// Parameters are values for _crate.cue's parameter schema.
	Parameters map[string]any
	// Lines narrows which lines install: a line set false here does not, a
	// line set true installs only if the crate also enables it, and a line not
	// named is left to the crate.
	Lines map[string]bool
	// Definitions narrows a line's members, keyed <line>/<name>, or */<name>
	// for that member in every line: a member set false here does not
	// install; one set true, or not named, does.
	Definitions map[string]bool
	// Namespace is where the definitions install.
	Namespace string
	Cluster   Cluster
	// APIs are the system.apis results.
	APIs map[string]bool
}

// conditionScope is what a crate's enabled may read: its own parameters,
// context and system, and the read-only packages. It never reads its
// installer.
func conditionScope(params *cue.Value) condition.Scope {
	return condition.Scope{
		Roots:      []string{condition.RootParameter, condition.RootContext, condition.RootSystem},
		Imports:    ConditionImports,
		Parameters: params,
	}
}

// Decide returns a copy of c with each line's Enabled set: the crate's own
// enabled, AND the line's, AND the installer's selection. The installer can
// switch a line off but never on. compiler serves conditions that import
// packages. c itself is left as parsed, since a fetched crate is shared.
func Decide(ctx context.Context, parsed *Crate, in Install, compiler condition.Compiler) (*Crate, error) {
	c := *parsed
	c.Lines = make(map[string]Line, len(parsed.Lines))
	for k, v := range parsed.Lines {
		c.Lines[k] = v
	}
	if err := decide(ctx, &c, in, compiler); err != nil {
		return nil, err
	}
	return &c, nil
}

func decide(ctx context.Context, c *Crate, in Install, compiler condition.Compiler) error {
	for v := range in.Lines {
		if _, ok := c.Lines[v]; !ok {
			return fmt.Errorf("crate %s has no line %s; it has %v", c.Name, v, sortedLineNames(c))
		}
	}
	params, err := effectiveParameters(c, in.Parameters)
	if err != nil {
		return err
	}
	base := map[string]any{
		"crate":     map[string]any{"name": c.Name, "version": c.Version},
		"namespace": in.Namespace,
		"cluster":   in.Cluster,
	}
	inputs := condition.Inputs{Parameter: params, Context: base, APIs: in.APIs}

	crateOn := !c.Disabled
	if crateOn && c.Condition != nil {
		if crateOn, _, err = c.Condition.Eval(ctx, inputs, compiler); err != nil {
			return err
		}
	}
	for _, v := range sortedLineNames(c) {
		line := c.Lines[v]
		on := line.Enabled && crateOn
		if on && line.Condition != nil {
			lineCtx := map[string]any{"apiVersion": v}
			for k, val := range base {
				lineCtx[k] = val
			}
			lineInputs := inputs
			lineInputs.Context = lineCtx
			var present bool
			if on, present, err = line.Condition.Eval(ctx, lineInputs, compiler); err != nil {
				return err
			}
			on = on || !present
		}
		if sel, named := in.Lines[v]; named && !sel {
			on = false
		}
		line.Enabled = on
		c.Lines[v] = line
	}
	if err := narrowMembers(c, in.Definitions); err != nil {
		return err
	}
	c.decided = true
	return nil
}

// effectiveParameters is values over the crate's parameter defaults.
func effectiveParameters(c *Crate, values map[string]any) (map[string]any, error) {
	if c.Parameters == nil {
		if len(values) > 0 {
			return nil, fmt.Errorf("crate %s parameters: the crate declares none", c.Name)
		}
		return map[string]any{}, nil
	}
	if values == nil {
		values = map[string]any{}
	}
	v := c.Parameters.Unify(c.Parameters.Context().Encode(values))
	if err := v.Validate(cue.Concrete(true)); err != nil {
		return nil, fmt.Errorf("crate %s parameters: %w", c.Name, err)
	}
	out := map[string]any{}
	if err := v.Decode(&out); err != nil {
		return nil, fmt.Errorf("crate %s parameters: %w", c.Name, err)
	}
	return out, nil
}

func sortedLineNames(c *Crate) []string {
	names := make([]string, 0, len(c.Lines))
	for v := range c.Lines {
		names = append(names, v)
	}
	sort.Strings(names)
	return names
}

// narrowMembers drops each member the installer sets false, keyed
// <line>/<name>; the line's definitions are copied, not edited in place.
func narrowMembers(c *Crate, sel map[string]bool) error {
	drop := map[string]map[string]bool{}
	for key, on := range sel {
		v, name, ok := strings.Cut(key, "/")
		if !ok || v == "" || name == "" {
			return fmt.Errorf("crate %s: %q: a member is selected as <line>/<name>", c.Name, key)
		}
		if v == "*" {
			matched := false
			for _, lv := range sortedLineNames(c) {
				for _, d := range c.Lines[lv].Definitions {
					if memberName(d) == name {
						matched = true
						if !on {
							if drop[lv] == nil {
								drop[lv] = map[string]bool{}
							}
							drop[lv][name] = true
						}
					}
				}
			}
			if !matched {
				return fmt.Errorf("crate %s: no line has member %s", c.Name, name)
			}
			continue
		}
		line, ok := c.Lines[v]
		if !ok {
			return fmt.Errorf("crate %s has no line %s; it has %v", c.Name, v, sortedLineNames(c))
		}
		var names []string
		found := false
		for _, d := range line.Definitions {
			n := memberName(d)
			names = append(names, n)
			found = found || n == name
		}
		if !found {
			sort.Strings(names)
			return fmt.Errorf("crate %s line %s has no member %s; it has %s", c.Name, v, name, strings.Join(names, ", "))
		}
		if !on {
			if drop[v] == nil {
				drop[v] = map[string]bool{}
			}
			drop[v][name] = true
		}
	}
	for v, names := range drop {
		line := c.Lines[v]
		kept := make([]map[string]interface{}, 0, len(line.Definitions))
		for _, d := range line.Definitions {
			if !names[memberName(d)] {
				kept = append(kept, d)
			}
		}
		line.Definitions = kept
		c.Lines[v] = line
	}
	return nil
}

func memberName(d map[string]interface{}) string {
	if meta, ok := d["metadata"].(map[string]interface{}); ok {
		if n, ok := meta["name"].(string); ok {
			return n
		}
	}
	return ""
}
