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
	"sort"
	"strings"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Installed is one definition of a crate the cluster holds, or one auxiliary
// object of a line.
type Installed struct {
	// Line and Member name it as Applications do, <crate>/<line>/<member>.
	// Member is empty for an auxiliary object.
	Line   string
	Member string
	// Object is the definition as installed, nil when only its use is known.
	// For an auxiliary object it is the object as the crate Application last
	// applied it.
	Object map[string]interface{}
	// Used reports that an Application uses it.
	Used bool
	// Auxiliary marks Object as an auxiliary object of Line.
	Auxiliary bool
	// Placement is where an auxiliary object installed, hub or runtime.
	Placement string
}

// InstalledReader reads the definitions of a crate the cluster holds, and the
// auxiliary objects of its lines.
type InstalledReader func(ctx context.Context, crateName string) ([]Installed, error)

// KeepInstalled returns a copy of decided that keeps each installed
// definition an Application uses, marked deprecated, where decided would no
// longer install it: a line the crate turns off installs again whole, as a
// line an installer deprecates does, and a line or member the crate no
// longer has installs as the cluster holds it, a line whole while any of its
// definitions is used, with the auxiliary objects it was installed with. by is the <crate>@<version> marked where no earlier
// version deprecated it. What no Application uses is left out, so the crate
// Application collects it. A definition an enabled line's definition of the
// same kind replaces is kept the same way, while used, as an addon keeps one
// it replaces; only an Application pinned to it uses it, since one naming it
// follows the replacement. Unused, it is never kept, even in a line kept
// whole.
func KeepInstalled(decided *Crate, installed []Installed, by string) *Crate {
	c := *decided
	c.Lines = make(map[string]Line, len(decided.Lines))
	for k, v := range decided.Lines {
		c.Lines[k] = v
	}
	replaced := replacedBy(decided)
	byLine := map[string][]Installed{}
	auxiliary := map[string][]Installed{}
	for _, i := range installed {
		if i.Member != "" && !i.Used && replaced.covers(i.Object, naming.Reference(decided.Name, i.Line, i.Member)) {
			continue
		}
		switch {
		case i.Line == "":
		case i.Auxiliary:
			auxiliary[i.Line] = append(auxiliary[i.Line], i)
		case i.Member != "":
			byLine[i.Line] = append(byLine[i.Line], i)
		}
	}
	for _, v := range sortedKeys(byLine) {
		defs := byLine[v]
		sort.Slice(defs, func(a, b int) bool { return defs[a].Member < defs[b].Member })
		line, exists := c.Lines[v]
		switch {
		case !exists:
			if kept := keptObjects(defs, by); anyUsed(defs) && len(kept) > 0 {
				place := keptPlacement(auxiliary[v])
				c.Lines[v] = Line{APIVersion: v, Enabled: true, Definitions: kept,
					Placement: place, Auxiliary: keptAuxiliary(auxiliary[v], place)}
			}
		case !line.Enabled:
			if anyUsed(defs) {
				line.Enabled = true
				line.Definitions = markedLine(replaced.without(decided.Name, v, line.Definitions), lineDeprecatedBy(defs, by))
				line.Definitions = append(line.Definitions, keptObjects(droppedUsed(line, defs), by)...)
				c.Lines[v] = line
			}
		default:
			if dropped := droppedUsed(line, defs); len(dropped) > 0 {
				line.Definitions = append(append([]map[string]interface{}{}, line.Definitions...), keptObjects(dropped, by)...)
				c.Lines[v] = line
			}
		}
	}
	return &c
}

// KeepDropped is what stays installed of crate name, version, once its
// installer no longer installs it: each line an Application uses, whole and
// marked deprecated, as KeepInstalled keeps a line the crate no longer has,
// with crateAuxiliary, the crate-level auxiliary objects it was installed
// with, so the kinds they serve stay served. by is the deprecated-by marked
// where no earlier version deprecated a definition. It is nil when no
// Application uses any of installed.
func KeepDropped(name, version string, crateAuxiliary, installed []Installed, by string) *Crate {
	place := keptPlacement(crateAuxiliary)
	c := &Crate{Name: name, Version: version, Placement: place, Auxiliary: keptAuxiliary(crateAuxiliary, place),
		Lines: map[string]Line{}, decided: true}
	kept := KeepInstalled(c, installed, by)
	if len(kept.Lines) == 0 {
		return nil
	}
	return kept
}

// keptPlacement is the default of a line kept for its auxiliary objects:
// hub when every one installed there, as a flat crate Application installs
// them, and runtime otherwise.
func keptPlacement(aux []Installed) string {
	for _, a := range aux {
		if a.Object != nil && a.Placement == oam.PlacementRuntime {
			return oam.PlacementRuntime
		}
	}
	return oam.PlacementHub
}

// keptAuxiliary are a dropped line's auxiliary objects, each marked where it
// installed when that is not place, the default of the line they are kept in,
// and it has no marker of its own; the rest take the default, so every one
// installs where it did.
func keptAuxiliary(aux []Installed, place string) []map[string]interface{} {
	var out []map[string]interface{}
	for _, a := range aux {
		if a.Object == nil {
			continue
		}
		obj := deepCopyJSONValue(a.Object).(map[string]interface{})
		if a.Placement != "" && a.Placement != place {
			meta, _ := obj["metadata"].(map[string]interface{})
			if meta == nil {
				meta = map[string]interface{}{}
				obj["metadata"] = meta
			}
			annotations, _ := meta["annotations"].(map[string]interface{})
			if _, marked := annotations[oam.AnnotationPlacement]; !marked {
				if annotations == nil {
					annotations = map[string]interface{}{}
					meta["annotations"] = annotations
				}
				annotations[oam.AnnotationPlacement] = a.Placement
			}
		}
		out = append(out, obj)
	}
	return out
}

func anyUsed(defs []Installed) bool {
	for _, d := range defs {
		if d.Used {
			return true
		}
	}
	return false
}

// droppedUsed are the used definitions of defs line no longer has.
func droppedUsed(line Line, defs []Installed) []Installed {
	has := map[string]bool{}
	for _, d := range line.Definitions {
		has[memberName(d)] = true
	}
	var out []Installed
	for _, d := range defs {
		if d.Used && !has[d.Member] {
			out = append(out, d)
		}
	}
	return out
}

// lineDeprecatedBy is the version that first deprecated any of a line's
// installed definitions, by when none has.
func lineDeprecatedBy(defs []Installed, by string) string {
	for _, d := range defs {
		if first := installedDeprecatedBy(d); first != "" {
			return first
		}
	}
	return by
}

func installedDeprecatedBy(d Installed) string {
	meta, _ := d.Object["metadata"].(map[string]interface{})
	annotations, _ := meta["annotations"].(map[string]interface{})
	first, _ := annotations[oam.AnnotationDefinitionDeprecatedBy].(string)
	return first
}

func markedLine(defs []map[string]interface{}, by string) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(defs))
	for _, d := range defs {
		out = append(out, markedDeprecated(d, by))
	}
	return out
}

// keptObjects are the installed definitions of defs with an object, as a
// line's source writes them, marked deprecated.
func keptObjects(defs []Installed, by string) []map[string]interface{} {
	var out []map[string]interface{}
	for _, d := range defs {
		if d.Object == nil {
			continue
		}
		first := installedDeprecatedBy(d)
		if first == "" {
			first = by
		}
		out = append(out, markedDeprecated(asSource(d), first))
	}
	return out
}

// asSource is an installed definition as its line's source wrote it: named
// by its member, with what the cluster and its Application set dropped, since
// the crate Application applies it again.
func asSource(d Installed) map[string]interface{} {
	out := map[string]interface{}{}
	for k, v := range d.Object {
		if k != "metadata" && k != "status" {
			out[k] = deepCopyJSONValue(v)
		}
	}
	meta := map[string]interface{}{"name": d.Member}
	installed, _ := d.Object["metadata"].(map[string]interface{})
	for _, field := range []string{"labels", "annotations"} {
		kept := map[string]interface{}{}
		set, _ := installed[field].(map[string]interface{})
		for k, v := range set {
			if !strings.HasPrefix(k, "app.oam.dev/") && !strings.HasPrefix(k, "kubectl.kubernetes.io/") {
				kept[k] = v
			}
		}
		if len(kept) > 0 {
			meta[field] = kept
		}
	}
	out["metadata"] = meta
	return out
}

// replacements are the references the definitions of a crate's enabled lines
// replace, with the kinds replacing each.
type replacements map[string]map[string]bool

// replacedBy reads what the definitions of c's enabled lines replace.
func replacedBy(c *Crate) replacements {
	out := replacements{}
	for _, line := range c.Lines {
		if !line.Enabled {
			continue
		}
		for _, d := range line.Definitions {
			meta, _ := d["metadata"].(map[string]interface{})
			olds, err := naming.ReplacesOf(stringMap(meta["labels"]), stringMap(meta["annotations"]))
			if err != nil {
				continue
			}
			kind, _ := d["kind"].(string)
			for _, old := range olds {
				if out[old] == nil {
					out[old] = map[string]bool{}
				}
				out[old][kind] = true
			}
		}
	}
	return out
}

// without is defs, the definitions of line in crate, less those replaced.
func (r replacements) without(crate, line string, defs []map[string]interface{}) []map[string]interface{} {
	var out []map[string]interface{}
	for _, d := range defs {
		if !r.covers(d, naming.Reference(crate, line, memberName(d))) {
			out = append(out, d)
		}
	}
	return out
}

// covers reports whether ref, a definition of obj's kind, is replaced. A
// definition known only by its use, with no object, is replaced by any kind.
func (r replacements) covers(obj map[string]interface{}, ref string) bool {
	kinds := r[ref]
	if obj == nil {
		return len(kinds) > 0
	}
	kind, _ := obj["kind"].(string)
	return kinds[kind]
}

func stringMap(v interface{}) map[string]string {
	m, _ := v.(map[string]interface{})
	out := make(map[string]string, len(m))
	for k, val := range m {
		if s, ok := val.(string); ok {
			out[k] = s
		}
	}
	return out
}
