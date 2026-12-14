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
	"fmt"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/kubevela/pkg/util/singleton"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	velacache "github.com/oam-dev/kubevela/pkg/cache"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// definitionKinds are the kinds of definition an addon or a crate installs.
var definitionKinds = []string{v1beta1.ComponentDefinitionKind, v1beta1.TraitDefinitionKind, v1beta1.PolicyDefinitionKind,
	v1beta1.WorkflowStepDefinitionKind, "SourceDefinition"}

// CrateUsage reports whether Applications use the installed definitions of
// a crate's line that counts admits, by member name and kind, and the
// deprecated-by value of the earliest version that deprecated them, empty
// when none has. A definition known only by its use has an empty kind.
type CrateUsage func(ctx context.Context, crateName, line string, counts func(member, kind string) bool) (inUse bool, deprecatedBy string, err error)

// ClusterCrateUsage reads crate usage from the definitions installed on cli's
// cluster and the Applications using them.
func ClusterCrateUsage(cli client.Client) CrateUsage {
	var users map[string][]types.NamespacedName
	return func(ctx context.Context, crateName, line string, counts func(member, kind string) bool) (bool, string, error) {
		defs, err := lineDefinitions(ctx, cli, crateName, line)
		if err != nil {
			return false, "", err
		}
		defs = slices.DeleteFunc(defs, func(d unstructured.Unstructured) bool {
			return !counts(crateMemberOf(&d, crateName, line), d.GetKind())
		})
		if len(defs) == 0 {
			return false, "", nil
		}
		if users == nil {
			if users, err = definitionUsers(ctx, cli); err != nil {
				return false, "", err
			}
		}
		inUse, by := false, ""
		for _, d := range defs {
			inUse = inUse || len(users[d.GetKind()+"/"+d.GetName()]) > 0
			if v := d.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy]; v != "" && (by == "" || deprecatedBefore(v, by)) {
				by = v
			}
		}
		return inUse, by, nil
	}
}

// deprecatedBefore reports whether deprecated-by value a names an earlier
// version than b. A version that is not semver is never earlier, so the first
// value read stands.
func deprecatedBefore(a, b string) bool {
	version := func(by string) *semver.Version {
		v, err := semver.NewVersion(by[strings.LastIndex(by, "@")+1:])
		if err != nil {
			return nil
		}
		return v
	}
	va, vb := version(a), version(b)
	return va != nil && vb != nil && va.LessThan(vb)
}

// ClusterInstalledCrate reads the definitions of a crate installed on cli's
// cluster, in any namespace, and whether Applications use each, and the
// auxiliary objects of its lines from the crate Application that installed
// them.
func ClusterInstalledCrate(cli client.Client) crate.InstalledReader {
	return func(ctx context.Context, crateName string) ([]crate.Installed, error) {
		defs, err := crateDefinitions(ctx, cli, client.MatchingLabels{velatypes.LabelDefinitionCrate: crateName})
		if err != nil || len(defs) == 0 {
			return nil, err
		}
		users, err := definitionUsers(ctx, cli)
		if err != nil {
			return nil, err
		}
		out := make([]crate.Installed, 0, len(defs))
		for i := range defs {
			d := &defs[i]
			line := d.GetLabels()[velatypes.LabelDefinitionCrateAPIVersion]
			out = append(out, crate.Installed{Line: line, Member: crateMemberOf(d, crateName, line), Object: d.Object,
				Used: len(users[d.GetKind()+"/"+d.GetName()]) > 0})
		}
		app := &unstructured.Unstructured{}
		app.SetGroupVersionKind(v1beta1.ApplicationKindVersionKind)
		err = cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: "crate-" + crateName}, app)
		if client.IgnoreNotFound(err) != nil {
			return nil, fmt.Errorf("read the crate Application of crate %s: %w", crateName, err)
		}
		if err == nil {
			out = append(out, crateservice.InstalledAuxiliary(app.Object, crateName)...)
		}
		return out, nil
	}
}

// ReferencedCrateUsage is crate usage given as the references Applications
// use, written as Applications write them: <crate>/<line>/<name>, with or
// without a pinned @<revision>. Every referenced line and member counts as
// installed, and none as deprecated before.
func ReferencedCrateUsage(refs []string) CrateUsage {
	return func(_ context.Context, crateName, line string, counts func(member, kind string) bool) (bool, string, error) {
		for _, ref := range refs {
			parts := strings.Split(velacache.BaseTypeName(ref), "/")
			if len(parts) == 3 && parts[0] == crateName && parts[1] == line && counts(parts[2], "") {
				return true, "", nil
			}
		}
		return false, "", nil
	}
}

// HubInstalledCrate is ClusterInstalledCrate on the client vela-core shares,
// read at each call, since startup registers its readers before the client is
// set.
func HubInstalledCrate() crate.InstalledReader {
	return func(ctx context.Context, crateName string) ([]crate.Installed, error) {
		return ClusterInstalledCrate(singleton.KubeClient.Get())(ctx, crateName)
	}
}

// ReferencedInstalledCrate is what a cluster holds of a crate given as the
// references Applications use, written as ReferencedCrateUsage takes them:
// each referenced member counts as installed and used, its object unknown.
func ReferencedInstalledCrate(refs []string) crate.InstalledReader {
	return func(_ context.Context, crateName string) ([]crate.Installed, error) {
		var out []crate.Installed
		for _, ref := range refs {
			parts := strings.Split(velacache.BaseTypeName(ref), "/")
			if len(parts) == 3 && parts[0] == crateName {
				out = append(out, crate.Installed{Line: parts[1], Member: parts[2], Used: true})
			}
		}
		return out, nil
	}
}

// KeepCrateLinesInUse keeps the crate lines and members Applications on
// cli's cluster use, see KeepCrateLinesUsed, and the crates the installed
// addon has that pkg no longer installs while Applications use them, see
// KeptCrate.
func KeepCrateLinesInUse(ctx context.Context, cli client.Client, pkg *InstallPackage) error {
	if err := KeepCrateLinesUsed(ctx, pkg, ClusterCrateUsage(cli)); err != nil {
		return err
	}
	return keepDroppedCrates(ctx, cli, pkg)
}

// KeepCrateLinesUsed records on pkg's plan each crate line, and each member
// of an inline crate's line, the plan leaves out that stays installed,
// deprecated, because usage says an Application uses it. The crate
// Application collects what it no longer renders, so a line or member is
// kept by rendering it; once nothing uses it, it is left out and collected.
func KeepCrateLinesUsed(ctx context.Context, pkg *InstallPackage, usage CrateUsage) error {
	plan := pkg.Plan
	if plan == nil {
		return nil
	}
	members := map[string]map[string]bool{}
	var names []string
	for _, c := range pkg.InlineCrates {
		names = append(names, c.Name)
		members[c.Name] = crateMembers(c)
	}
	for _, imp := range pkg.Imports {
		if imp.Enabled {
			names = append(names, imp.Crate)
		}
	}
	replaced := replacedByInstalled(pkg.InlineCrates, plan)
	used := func(name, line string, counts func(member, kind string) bool) (bool, string, error) {
		inUse, by, err := usage(ctx, name, line, counts)
		if by == "" {
			by = oam.DeprecatedByAddon(pkg.Name, pkg.Version)
		}
		return inUse, by, err
	}
	keep := func(name string, set func(*CratePlan)) {
		if plan.Crates == nil {
			plan.Crates = map[string]CratePlan{}
		}
		cp := plan.Crates[name]
		set(&cp)
		plan.Crates[name] = cp
	}
	for _, name := range names {
		if cp, ok := plan.Crates[name]; ok {
			cp.DeprecatedLines, cp.DeprecatedDefinitions = nil, nil
			plan.Crates[name] = cp
		}
		lines, selected := plan.CrateSelection(name)
		for _, line := range sortedKeys(lines) {
			if lines[line] {
				continue
			}
			inUse, by, err := used(name, line, func(member, kind string) bool {
				return !replaced.covers(kind, naming.Reference(name, line, member))
			})
			if err != nil {
				return err
			}
			if inUse {
				keep(name, func(cp *CratePlan) {
					if cp.DeprecatedLines == nil {
						cp.DeprecatedLines = map[string]string{}
					}
					cp.DeprecatedLines[line] = by
				})
			}
		}
		for _, key := range sortedKeys(members[name]) {
			line, member, _ := strings.Cut(key, "/")
			if !memberOff(selected, key) {
				continue
			}
			inUse, by, err := used(name, line, func(m, kind string) bool {
				return m == member && !replaced.covers(kind, naming.Reference(name, line, member))
			})
			if err != nil {
				return err
			}
			if inUse {
				keep(name, func(cp *CratePlan) {
					if cp.DeprecatedDefinitions == nil {
						cp.DeprecatedDefinitions = map[string]string{}
					}
					cp.DeprecatedDefinitions[key] = by
				})
			}
		}
	}
	return nil
}

// memberOff reports whether the plan leaves out the member key,
// <line>/<name>, by name or on every line.
func memberOff(selected map[string]bool, key string) bool {
	_, member, _ := strings.Cut(key, "/")
	if on, named := selected[key]; named && !on {
		return true
	}
	on, named := selected["*/"+member]
	return named && !on
}

// replacements are crate references replaced, with the kinds replacing each.
type replacements map[string]map[string]bool

// covers reports whether ref, a definition of kind, is replaced by a
// definition of its kind. A definition known only by its use, of no kind, is
// replaced by any.
func (r replacements) covers(kind, ref string) bool {
	if kind == "" {
		return len(r[ref]) > 0
	}
	return r[ref][kind]
}

// replacedByInstalled are the crate references the definitions plan installs
// from inline crates declare they replace, so the plan keeps none of them for
// the Applications using them: those resolve to the replacing definition. A
// definition is installed when its line is, by the plan or else by the crate,
// and the plan does not leave it out. An imported crate's definitions are not
// known here; its crate render leaves out what it replaces.
func replacedByInstalled(crates []*crate.Crate, plan *Plan) replacements {
	out := replacements{}
	for _, c := range crates {
		lines, selected := plan.CrateSelection(c.Name)
		for v, line := range c.Lines {
			on := line.Enabled
			if sel, named := lines[v]; named {
				on = sel
			}
			if !on {
				continue
			}
			for _, d := range line.Definitions {
				meta, _ := d["metadata"].(map[string]interface{})
				name, _ := meta["name"].(string)
				if memberOff(selected, v+"/"+name) {
					continue
				}
				olds, err := naming.ReplacesOf(stringValues(meta["labels"]), stringValues(meta["annotations"]))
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
	}
	return out
}

func stringValues(v interface{}) map[string]string {
	m, _ := v.(map[string]interface{})
	out := make(map[string]string, len(m))
	for k, val := range m {
		if s, ok := val.(string); ok {
			out[k] = s
		}
	}
	return out
}

// crateMembers are the members of each line of c, keyed <line>/<name>.
func crateMembers(c *crate.Crate) map[string]bool {
	out := map[string]bool{}
	for v, line := range c.Lines {
		for _, d := range line.Definitions {
			if meta, ok := d["metadata"].(map[string]interface{}); ok {
				if n, ok := meta["name"].(string); ok && n != "" {
					out[v+"/"+n] = true
				}
			}
		}
	}
	return out
}

// crateMemberOf is the member name of an installed crate definition of line
// in crateName, read from its full-name annotation; empty when it has none.
func crateMemberOf(d *unstructured.Unstructured, crateName, line string) string {
	member, ok := strings.CutPrefix(d.GetAnnotations()[velatypes.AnnoDefinitionCrateFullName], naming.FullName(crateName, line, ""))
	if !ok {
		return ""
	}
	return member
}

// lineDefinitions are the installed definitions of one crate line, in any
// namespace.
func lineDefinitions(ctx context.Context, cli client.Client, crateName, line string) ([]unstructured.Unstructured, error) {
	return crateDefinitions(ctx, cli, client.MatchingLabels{velatypes.LabelDefinitionCrate: crateName, velatypes.LabelDefinitionCrateAPIVersion: line})
}

// crateDefinitions are the installed definitions matching a crate's labels,
// in any namespace, each with its kind set.
func crateDefinitions(ctx context.Context, cli client.Client, labels client.MatchingLabels) ([]unstructured.Unstructured, error) {
	var out []unstructured.Unstructured
	for _, kind := range definitionKinds {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(v1beta1.SchemeGroupVersion.WithKind(kind + "List"))
		err := cli.List(ctx, list, labels)
		if meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list the %ss of crate %s: %w", kind, labels[velatypes.LabelDefinitionCrate], err)
		}
		for _, d := range list.Items {
			d.SetKind(kind)
			out = append(out, d)
		}
	}
	return out, nil
}

// crateTypeOf is how Applications write an installed crate definition,
// <crate>/<line>/<name>.
func crateTypeOf(d *unstructured.Unstructured) string {
	crateName, line := d.GetLabels()[velatypes.LabelDefinitionCrate], d.GetLabels()[velatypes.LabelDefinitionCrateAPIVersion]
	return crateName + "/" + line + "/" + crateMemberOf(d, crateName, line)
}

// keptCrateDefinitions are the installed crate definitions plan keeps
// deprecated, by crate, line and member, with the Applications using each.
func keptCrateDefinitions(ctx context.Context, cli client.Client, plan *Plan, users func() (map[string][]types.NamespacedName, error)) ([]DeprecatedDefinition, error) {
	if plan == nil {
		return nil, nil
	}
	var out []DeprecatedDefinition
	for _, name := range sortedKeys(plan.Crates) {
		kept := map[string]string{}
		for line, by := range plan.Crates[name].DeprecatedLines {
			kept[line+"/"] = by
		}
		for key, by := range plan.Crates[name].DeprecatedDefinitions {
			kept[key] = by
		}
		for _, key := range sortedKeys(kept) {
			line, member, _ := strings.Cut(key, "/")
			defs, err := lineDefinitions(ctx, cli, name, line)
			if err != nil {
				return nil, err
			}
			for i := range defs {
				d := &defs[i]
				if member != "" && crateMemberOf(d, name, line) != member {
					continue
				}
				used, err := users()
				if err != nil {
					return nil, err
				}
				out = append(out, DeprecatedDefinition{DefinitionRef: DefinitionRef{Kind: d.GetKind(), Name: d.GetName()},
					Type: crateTypeOf(d), By: kept[key], UsedBy: used[d.GetKind()+"/"+d.GetName()]})
			}
		}
	}
	return out, nil
}
