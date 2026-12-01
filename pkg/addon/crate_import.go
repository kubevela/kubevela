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
	"slices"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue/cuecontext"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/policy"
	"github.com/oam-dev/kubevela/pkg/policy/placement"
)

// CrateImport is one crates/_imports.cue entry: an external crate the
// addon references by name, resolved from a crate registry when the addon's
// rendered type: crate component reconciles.
type CrateImport struct {
	// Crate is the crate name.
	Crate string
	// Enabled gates whether this import is installed. Absent in the source
	// file defaults to true.
	Enabled bool
	// Registry is the named crate registry to resolve Crate from; empty
	// selects the only configured registry, or the one named catalog when
	// there are several.
	Registry string
	// Version is the crate package version to install: exact, a semver range
	// resolved when the crate renders, or empty for the latest.
	Version string
	// Placement is where the crate's runtime objects go. Nil means the entry
	// sets no placement, so the component carries none, as before.
	Placement *ImportPlacement
	// Lines are the definition modules the entry installs as the lines of a
	// crate named Crate, keyed by apiLine. Nil for an entry that imports a
	// published crate. A module import has no Registry or Version of its own.
	Lines map[string]crate.Source
	// Versions are the lines of the crate the entry allows, sorted; every
	// other line is left out. Nil allows every line.
	Versions []string
}

// narrow is the line selection a crate component carries: lines, with each
// line Versions does not allow off unless deprecated keeps it, and every
// other line off.
func (imp CrateImport) narrow(lines map[string]bool, deprecated map[string]string) map[string]bool {
	if imp.Versions == nil {
		return lines
	}
	out := map[string]bool{crate.AllLines: false}
	for _, v := range imp.Versions {
		on, named := lines[v]
		out[v] = on || !named
	}
	for v, on := range lines {
		if _, allowed := out[v]; !allowed {
			out[v] = on && deprecated[v] != ""
		}
	}
	return out
}

// ModuleCrate is the crate a module import installs: one line per apiLine,
// each naming its module as its source, at the addon's version, so upgrading
// the addon is what moves it.
func (imp CrateImport) ModuleCrate(addonVersion string) *crate.Crate {
	c := &crate.Crate{Name: imp.Crate, Version: addonVersion, Lines: make(map[string]crate.Line, len(imp.Lines))}
	for v, src := range imp.Lines {
		src := src
		c.Lines[v] = crate.Line{APIVersion: v, Enabled: true, Source: &src}
	}
	return c
}

// ImportPlacement is an import's placement field. Either FromPolicy names one
// of the addon Application's own topology policies, resolved when the
// component is rendered, or the literal fields are copied as they are.
type ImportPlacement struct {
	Clusters             []string
	ClusterLabelSelector map[string]string
	AllowEmpty           bool
	FromPolicy           string
}

// rawCrateImports is the crates/_imports.cue file shape.
type rawCrateImports struct {
	Imports []rawCrateImport `json:"imports"`
}

// rawCrateImport is one raw imports[] entry before validation/flattening.
type rawCrateImport struct {
	Crate     string           `json:"crate"`
	Enabled   *bool            `json:"enabled"`
	Sources   []rawCrateSource `json:"sources"`
	Placement *rawPlacement    `json:"placement"`
}

// rawPlacement is one raw placement field. AllowEmpty is a pointer so a
// fromPolicy entry that also sets it can be told apart from one that does not.
type rawPlacement struct {
	Clusters             []string          `json:"clusters"`
	ClusterLabelSelector map[string]string `json:"clusterLabelSelector"`
	AllowEmpty           *bool             `json:"allowEmpty"`
	FromPolicy           string            `json:"fromPolicy"`
}

// rawCrateSource is one raw sources[] entry: a published crate, or with
// apiLine a definition module installed as that line. OCI and Git are read
// only to refuse them: a source names a configured registry, never an address.
type rawCrateSource struct {
	Name     string      `json:"name"`
	Registry string      `json:"registry"`
	Version  string      `json:"version"`
	Versions []string    `json:"versions"`
	APILine  string      `json:"apiLine"`
	OCI      interface{} `json:"oci"`
	Git      interface{} `json:"git"`
}

// checkAddress refuses a source that names an address: an oci or git field,
// or a registry that is not a registry name.
func (src rawCrateSource) checkAddress(crateName string) error {
	where := fmt.Sprintf("crates/_imports.cue crate %q", crateName)
	switch {
	case src.OCI != nil:
		return naming.AddressFieldError("sources[].oci", where)
	case src.Git != nil:
		return naming.AddressFieldError("sources[].git", where)
	}
	return naming.CheckRegistryRef(src.Registry, where)
}

// parseCrateImports parses a crates/_imports.cue file's contents into its
// CrateImport entries. Every entry must declare exactly one sources[] entry
// _imports.cue is evaluated as literal CUE data only -- no
// context.*/parameter.* expressions.
func parseCrateImports(data string) ([]CrateImport, error) {
	if err := nesting.Check(data, nesting.MaxDepth); err != nil {
		return nil, fmt.Errorf("_imports.cue: %w", err)
	}
	val := cuecontext.New().CompileString(data)
	if err := val.Err(); err != nil {
		return nil, fmt.Errorf("compile crates/_imports.cue: %w", err)
	}
	var raw rawCrateImports
	if err := val.Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode crates/_imports.cue: %w", err)
	}

	imports := make([]CrateImport, 0, len(raw.Imports))
	for _, imp := range raw.Imports {
		if imp.Crate == "" {
			return nil, fmt.Errorf("crates/_imports.cue: import missing required field \"crate\"")
		}
		enabled := true
		if imp.Enabled != nil {
			enabled = *imp.Enabled
		}
		for _, src := range imp.Sources {
			if err := src.checkAddress(imp.Crate); err != nil {
				return nil, err
			}
		}
		lines, err := moduleLines(imp)
		if err != nil {
			return nil, err
		}
		if lines != nil {
			if imp.Placement != nil {
				return nil, fmt.Errorf("crates/_imports.cue: crate %q: placement has no effect on module lines; a module installs definitions only, which stay on the hub", imp.Crate)
			}
			imports = append(imports, CrateImport{Crate: imp.Crate, Enabled: enabled, Lines: lines})
			continue
		}
		if len(imp.Sources) != 1 {
			return nil, fmt.Errorf(
				"crates/_imports.cue: crate %q must declare exactly one sources[] entry (found %d); only sources naming an apiLine may be several",
				imp.Crate, len(imp.Sources))
		}
		src := imp.Sources[0]
		if src.Name != "" {
			return nil, fmt.Errorf("crates/_imports.cue: crate %q: source name names a module, which needs apiLine to say which line it installs as", imp.Crate)
		}
		versions, err := allowedLines(imp.Crate, src.Versions)
		if err != nil {
			return nil, err
		}
		if err := naming.CheckVersion(src.Version, fmt.Sprintf("crates/_imports.cue crate %q", imp.Crate)); err != nil {
			return nil, err
		}
		place, err := importPlacement(imp.Crate, imp.Placement)
		if err != nil {
			return nil, err
		}
		imports = append(imports, CrateImport{
			Crate:     imp.Crate,
			Enabled:   enabled,
			Registry:  src.Registry,
			Version:   src.Version,
			Placement: place,
			Versions:  versions,
		})
	}
	return imports, nil
}

// allowedLines checks and sorts a source's versions, the lines it allows.
func allowedLines(crateName string, versions []string) ([]string, error) {
	if len(versions) == 0 {
		return nil, nil
	}
	out := append([]string{}, versions...)
	for _, v := range out {
		if !naming.IsValidAPIVersion(v) {
			return nil, fmt.Errorf("crates/_imports.cue: crate %q: versions names %q, which is not an API line; it must match %s", crateName, v, naming.APIVersionPattern())
		}
	}
	sort.Strings(out)
	return out, nil
}

// moduleLines reads an entry whose sources name apiLines: each a definition
// module installed as that line. Every source must then name a distinct line,
// and none may also filter by versions. It is nil for an entry with no
// apiLine, which imports a published crate.
func moduleLines(imp rawCrateImport) (map[string]crate.Source, error) {
	named := 0
	for _, src := range imp.Sources {
		if src.APILine != "" {
			named++
		}
	}
	if named == 0 {
		return nil, nil
	}
	fail := func(format string, args ...any) error {
		return fmt.Errorf("crates/_imports.cue: crate %q: %s", imp.Crate, fmt.Sprintf(format, args...))
	}
	if named != len(imp.Sources) {
		return nil, fail("every source must name its apiLine once one does; a module installs as a line and a crate brings its own")
	}
	lines := make(map[string]crate.Source, len(imp.Sources))
	for _, src := range imp.Sources {
		if len(src.Versions) > 0 {
			return nil, fail("apiLine and versions cannot be combined; apiLine names the one line a module installs as")
		}
		if !naming.IsValidAPIVersion(src.APILine) {
			return nil, fail("apiLine %q is invalid, must match %s", src.APILine, naming.APIVersionPattern())
		}
		if _, dup := lines[src.APILine]; dup {
			return nil, fail("two sources install line %s twice; each apiLine takes one module", src.APILine)
		}
		mod := crate.Source{Name: src.Name, Version: src.Version, Registry: src.Registry}
		if err := crate.ValidateSource(mod, "crates/_imports.cue apiLine "+src.APILine); err != nil {
			return nil, fail("%v", err)
		}
		lines[src.APILine] = mod
	}
	return lines, nil
}

// importPlacement checks one entry's placement field. fromPolicy cannot be
// mixed with a literal field, and a literal placement must pass the same check
// the crate provider applies to the component property, so a bad entry fails
// the addon load instead of the later crate render.
func importPlacement(crate string, raw *rawPlacement) (*ImportPlacement, error) {
	if raw == nil {
		return nil, nil
	}
	if raw.FromPolicy != "" {
		if raw.Clusters != nil || raw.ClusterLabelSelector != nil || raw.AllowEmpty != nil {
			return nil, fmt.Errorf("crates/_imports.cue: crate %q: placement.fromPolicy cannot be combined with clusters, clusterLabelSelector or allowEmpty", crate)
		}
		return &ImportPlacement{FromPolicy: raw.FromPolicy}, nil
	}
	place := &ImportPlacement{Clusters: raw.Clusters, ClusterLabelSelector: raw.ClusterLabelSelector}
	if raw.AllowEmpty != nil {
		place.AllowEmpty = *raw.AllowEmpty
	}
	if err := placement.Validate(place.policyPlacement()); err != nil {
		return nil, fmt.Errorf("crates/_imports.cue: crate %q: %w", crate, err)
	}
	return place, nil
}

// policyPlacement is p's literal fields as the placement type the crate
// provider checks.
func (p *ImportPlacement) policyPlacement() *v1alpha1.Placement {
	return &v1alpha1.Placement{Clusters: p.Clusters, ClusterLabelSelector: p.ClusterLabelSelector, AllowEmpty: p.AllowEmpty}
}

// readCrateImportsFile reads crates/_imports.cue (when present) and parses
// it into InstallPackage.Imports.
func readCrateImportsFile(a *InstallPackage, reader AsyncReader, readPath string) error {
	data, err := reader.ReadFile(readPath)
	if err != nil {
		return err
	}
	imports, err := parseCrateImports(data)
	if err != nil {
		return err
	}
	a.Imports = imports
	return nil
}

// crateComponentName is the name of the component that installs a crate:
// the name the installed addon Application gives it, while no other
// component takes it, else crate-<crate>, the name of the crate Application
// it holds. installed maps each crate to its installed component's name.
func crateComponentName(addon, crateName string, installed map[string]string, used map[string]bool) (string, error) {
	if name, ok := installed[crateName]; ok && !used[name] {
		return name, nil
	}
	name := "crate-" + crateName
	if used[name] {
		return "", fmt.Errorf("addon %s: component %q is the name of the component that installs crate %s; give the addon's own component another name", addon, name, crateName)
	}
	return name, nil
}

// InstalledCrateComponents maps each crate the installed addon Application
// appName installs to the name of the component installing it: a type: crate
// component, or a k8s-objects component holding a crate Application. It is
// nil when the addon is not installed.
func InstalledCrateComponents(ctx context.Context, cli client.Reader, appName string) (map[string]string, error) {
	app := &v1beta1.Application{}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: appName}, app); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the installed addon Application %s: %w", appName, err)
	}
	return crateComponentsOf(app), nil
}

// crateComponentsOf maps each crate the addon Application app installs to
// the name of the component installing it.
func crateComponentsOf(app *v1beta1.Application) map[string]string {
	out := map[string]string{}
	for _, c := range app.Spec.Components {
		var props struct {
			Crate   string `json:"crate"`
			Objects []struct {
				Kind     string `json:"kind"`
				Metadata struct {
					Labels map[string]string `json:"labels"`
				} `json:"metadata"`
			} `json:"objects"`
		}
		if c.Properties != nil {
			if err := json.Unmarshal(c.Properties.Raw, &props); err != nil {
				continue
			}
		}
		switch c.Type {
		case "crate":
			name := props.Crate
			if name == "" {
				name = c.Name
			}
			out[name] = c.Name
		case "k8s-objects":
			if len(props.Objects) == 1 && props.Objects[0].Kind == v1beta1.ApplicationKind {
				if name := props.Objects[0].Metadata.Labels[types.LabelDefinitionCrate]; name != "" {
					out[name] = c.Name
				}
			}
		}
	}
	return out
}

// RenderCrateComponents builds one type: crate ApplicationComponent per
// enabled crates/_imports.cue entry. A crate name claimed anywhere else in
// the addon too -- a hand-written type: crate component in template.cue, or
// an inline crates/<name>/ -- fails the whole render; see
// checkCrateNameCollisions. Each emitted component depends on every name in
// resourceComponentNames, so the crate's resources never apply
// before the addon's own operators and CRDs are healthy. policies are the
// rendered addon Application's own policies, which an import's
// placement.fromPolicy names. installed maps each crate to the name of the
// component the installed addon Application installs it with.
func RenderCrateComponents(addon *InstallPackage, existingComponents []common2.ApplicationComponent, resourceComponentNames []string, policies []v1beta1.AppPolicy, installed map[string]string) ([]common2.ApplicationComponent, error) {
	declaredBy := crateDeclaredBy(existingComponents, addon.Imports, addon.InlineCrates)
	if err := checkCrateNameCollisions(declaredBy); err != nil {
		return nil, err
	}

	usedNames := make(map[string]bool, len(existingComponents))
	for _, c := range existingComponents {
		usedNames[c.Name] = true
	}

	var comps []common2.ApplicationComponent
	for _, imp := range addon.Imports {
		// A module import renders with the inline crates.
		if !imp.Enabled || imp.Lines != nil {
			continue
		}
		properties := map[string]interface{}{"crate": imp.Crate}
		if imp.Registry != "" {
			properties["registry"] = imp.Registry
		}
		if imp.Version != "" {
			properties["version"] = imp.Version
		}
		lines, members := addon.Plan.CrateSelection(imp.Crate)
		if members != nil {
			return nil, fmt.Errorf("addon %s: %s selects definitions of the imported crate %s (%s); an imported crate installs whole lines, so select its lines instead",
				addon.Name, MetadataCUEFileName, imp.Crate, memberRefs(imp.Crate, members))
		}
		deprecated := addon.Plan.CrateDeprecated(imp.Crate)
		if lines = imp.narrow(lines, deprecated); lines != nil {
			properties["lines"] = lines
		}
		if deprecated != nil {
			properties["deprecatedLines"] = deprecated
		}
		if params := addon.Plan.CrateParameters(imp.Crate); params != nil {
			properties["parameters"] = params
		}
		place, err := cratePlacement(addon.Name, importSource(imp.Crate), imp.Placement, policies)
		if err != nil {
			return nil, err
		}
		properties["placement"] = placement.TopologyProperties(*place)
		raw, err := json.Marshal(properties)
		if err != nil {
			return nil, fmt.Errorf("render crate component %q for addon %q: %w", imp.Crate, addon.Name, err)
		}
		componentName, err := crateComponentName(addon.Name, imp.Crate, installed, usedNames)
		if err != nil {
			return nil, err
		}
		comps = append(comps, common2.ApplicationComponent{
			Name:       componentName,
			Type:       "crate",
			Properties: &runtime.RawExtension{Raw: raw},
			DependsOn:  slices.Clone(resourceComponentNames),
		})
		usedNames[componentName] = true
	}
	return comps, nil
}

// cratePlacement is where one of an addon's crates goes: its own placement
// when it sets one, else where the addon goes. An addon with no topology
// policy installs on the hub. An addon with one goes where that policy
// selects. An addon with several leaves the choice to the crate, which must
// then name one with fromPolicy.
func cratePlacement(addonName string, src placementSource, own *ImportPlacement, policies []v1beta1.AppPolicy) (*v1alpha1.Placement, error) {
	if own != nil {
		return resolvePlacement(src.prefix, own, policies)
	}
	var topologies []v1beta1.AppPolicy
	for _, p := range policies {
		if p.Type == v1alpha1.TopologyPolicyType {
			topologies = append(topologies, p)
		}
	}
	switch len(topologies) {
	case 0:
		return hubPlacement(), nil
	case 1:
		resolved, err := topologyPlacement(topologies[0])
		if err != nil {
			return nil, fmt.Errorf("addon %q: topology policy %q: %w", addonName, topologies[0].Name, err)
		}
		// A topology that selects no cluster places the addon on the hub.
		if resolved.Clusters == nil && resolved.ClusterLabelSelector == nil {
			return hubPlacement(), nil
		}
		if err := placement.Validate(resolved); err != nil {
			return nil, fmt.Errorf("addon %q: topology policy %q: %w", addonName, topologies[0].Name, err)
		}
		return resolved, nil
	default:
		names := make([]string, len(topologies))
		for i, p := range topologies {
			names[i] = strconv.Quote(p.Name)
		}
		return nil, fmt.Errorf("addon %q places itself with several topology policies (%s), so crate %q must name one with %s",
			addonName, strings.Join(names, ", "), src.crate, src.howToName)
	}
}

// placementSource is where a crate's own placement is written, for messages.
type placementSource struct {
	crate string
	// prefix starts an error about the crate's own placement.
	prefix string
	// howToName says how the crate names one of several topology policies.
	howToName string
}

// importSource is an import's placement in crates/_imports.cue.
func importSource(crate string) placementSource {
	return placementSource{crate: crate, prefix: fmt.Sprintf("%s: crate %q", CratesImportsFileName, crate),
		howToName: "placement.fromPolicy in " + CratesImportsFileName}
}

// inlineSource is an inline crate's placement in its own _crate.cue.
func inlineSource(crate string) placementSource {
	file := fmt.Sprintf("%s/%s/_crate.cue", CratesDirName, crate)
	return placementSource{crate: crate, prefix: file, howToName: "placement: fromPolicy in " + file}
}

// hubPlacement selects the hub alone.
func hubPlacement() *v1alpha1.Placement {
	return &v1alpha1.Placement{Clusters: []string{pkgmulticluster.Local}}
}

// resolvePlacement returns a crate's own placement. A literal placement is
// used as it is. fromPolicy copies the named topology policy's placement.
// prefix starts each error.
func resolvePlacement(prefix string, place *ImportPlacement, policies []v1beta1.AppPolicy) (*v1alpha1.Placement, error) {
	if place.FromPolicy == "" {
		return place.policyPlacement(), nil
	}
	idx := slices.IndexFunc(policies, func(p v1beta1.AppPolicy) bool { return p.Name == place.FromPolicy })
	if idx < 0 {
		return nil, fmt.Errorf("%s: placement.fromPolicy %q: no such policy", prefix, place.FromPolicy)
	}
	pol := policies[idx]
	if pol.Type != v1alpha1.TopologyPolicyType {
		return nil, fmt.Errorf("%s: placement.fromPolicy %q is a %s policy, not topology", prefix, place.FromPolicy, pol.Type)
	}
	resolved, err := topologyPlacement(pol)
	if err == nil {
		err = placement.Validate(resolved)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: placement.fromPolicy %q: %w", prefix, place.FromPolicy, err)
	}
	return resolved, nil
}

// topologyPlacement copies a topology policy's clusters, clusterLabelSelector
// and allowEmpty, never its namespace: the namespace of a crate's objects
// follows the installing Application, not the addon's policy.
func topologyPlacement(pol v1beta1.AppPolicy) (*v1alpha1.Placement, error) {
	var spec v1alpha1.TopologyPolicySpec
	if pol.Properties != nil && len(pol.Properties.Raw) > 0 {
		if err := json.Unmarshal(pol.Properties.Raw, &spec); err != nil {
			return nil, err
		}
	}
	// Read the selector the way the topology policy itself does, so the crate
	// goes where the addon goes: the deprecated clusterSelector spelling counts
	// only while the DeprecatedPolicySpec feature gate is on.
	selector := policy.GetClusterLabelSelectorInTopology(&spec)
	if spec.Clusters == nil && selector == nil && spec.DeprecatedClusterSelector != nil {
		return nil, fmt.Errorf("the policy sets the deprecated clusterSelector, which is ignored unless the %s feature gate is on; use clusterLabelSelector", features.DeprecatedPolicySpec)
	}
	return &v1alpha1.Placement{Clusters: spec.Clusters, ClusterLabelSelector: selector, AllowEmpty: spec.AllowEmpty}, nil
}

// memberRefs names a crate's selected members as metadata.cue does.
func memberRefs(crateName string, members map[string]bool) string {
	refs := make([]string, 0, len(members))
	for _, m := range sortedKeys(members) {
		refs = append(refs, crateName+"/"+m)
	}
	return strings.Join(refs, ", ")
}
