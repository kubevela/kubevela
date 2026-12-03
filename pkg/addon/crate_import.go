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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"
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
	// RuntimeClusters is where the crate's runtime objects go. Nil means the
	// entry sets none, so the crate goes where the addon goes.
	RuntimeClusters *ImportPlacement
	// Modules are the definition modules the entry installs as the lines of a
	// crate named Crate, keyed by line. Nil for an entry that imports a
	// published crate. A module import has no Registry or Version of its own.
	Modules map[string]crate.Source
}

// ModuleCrate is the crate a module import installs: one line per module,
// each naming its module as its source, at the addon's version, so upgrading
// the addon is what moves it.
func (imp CrateImport) ModuleCrate(addonVersion string) *crate.Crate {
	c := &crate.Crate{Name: imp.Crate, Version: addonVersion, Lines: make(map[string]crate.Line, len(imp.Modules))}
	for v, src := range imp.Modules {
		src := src
		c.Lines[v] = crate.Line{APIVersion: v, Enabled: true, Source: &src}
	}
	return c
}

// ImportPlacement is a runtimeClusters field. Either FromPolicy names one of
// the addon Application's own topology policies, resolved when the component
// is rendered, or the literal fields are copied as they are.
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

// rawCrateImport is one raw imports[] entry before validation. OCI and Git
// are read only to refuse them: an import names a configured registry, never
// an address.
type rawCrateImport struct {
	Crate           string                     `json:"crate"`
	Enabled         *bool                      `json:"enabled"`
	Registry        string                     `json:"registry"`
	Version         string                     `json:"version"`
	RuntimeClusters *rawPlacement              `json:"runtimeClusters"`
	Modules         map[string]rawModuleSource `json:"modules"`
	OCI             interface{}                `json:"oci"`
	Git             interface{}                `json:"git"`

	// Sources and Placement are the 1.12.0-alpha.3 spellings, read by
	// legacyImport. Deprecated: removed in v1.13.
	Sources   []rawLegacySource `json:"sources"`
	Placement *rawPlacement     `json:"placement"`
}

// rawPlacement is one raw runtimeClusters field. AllowEmpty is a pointer so a
// fromPolicy entry that also sets it can be told apart from one that does not.
type rawPlacement struct {
	Clusters             []string          `json:"clusters"`
	ClusterLabelSelector map[string]string `json:"clusterLabelSelector"`
	AllowEmpty           *bool             `json:"allowEmpty"`
	FromPolicy           string            `json:"fromPolicy"`
}

// rawModuleSource is one modules.<line> entry: a definition module installed
// as that line.
type rawModuleSource struct {
	Name     string      `json:"name"`
	Registry string      `json:"registry"`
	Version  string      `json:"version"`
	OCI      interface{} `json:"oci"`
	Git      interface{} `json:"git"`
}

// rawLegacySource is one 1.12.0-alpha.3 sources[] entry. APILine and Name are
// read only to refuse them with the modules spelling.
// Deprecated: removed in v1.13.
type rawLegacySource struct {
	Registry string      `json:"registry"`
	Version  string      `json:"version"`
	Versions []string    `json:"versions"`
	APILine  string      `json:"apiLine"`
	Name     string      `json:"name"`
	OCI      interface{} `json:"oci"`
	Git      interface{} `json:"git"`
}

// checkAddress refuses an address where a registry name belongs: an oci or
// git field, or a registry that is not a registry name. field prefixes the
// field names in the message.
func checkAddress(field string, oci, git interface{}, registry, where string) error {
	switch {
	case oci != nil:
		return naming.AddressFieldError(field+"oci", where)
	case git != nil:
		return naming.AddressFieldError(field+"git", where)
	}
	return naming.CheckRegistryRef(registry, where)
}

// legacyImport reads an entry written in the 1.12.0-alpha.3 shape: a
// one-entry sources list holding registry and version, and placement for
// runtimeClusters. versions there was never enforced and is ignored with a
// warning. Deprecated: the alpha.3 shape is read for 1.12 only, removed in v1.13.
func legacyImport(imp *rawCrateImport) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("crates/_imports.cue: crate %q: %s", imp.Crate, fmt.Sprintf(format, args...))
	}
	if imp.Placement != nil {
		if imp.RuntimeClusters != nil {
			return fail("placement is the older spelling of runtimeClusters; set runtimeClusters only")
		}
		imp.RuntimeClusters, imp.Placement = imp.Placement, nil
	}
	if imp.Sources == nil {
		return nil
	}
	if imp.Registry != "" || imp.Version != "" || imp.Modules != nil {
		return fail("sources is the older spelling of registry and version on the import; set those only")
	}
	for _, src := range imp.Sources {
		if src.APILine != "" || src.Name != "" {
			return fail("a module is written modules: {<line>: {name, version, registry}}, not as a source with apiLine")
		}
		if err := checkAddress("sources[].", src.OCI, src.Git, src.Registry, fmt.Sprintf("crates/_imports.cue crate %q", imp.Crate)); err != nil {
			return err
		}
	}
	if len(imp.Sources) != 1 {
		return fail("write registry and version on the import itself (sources holds %d entries)", len(imp.Sources))
	}
	src := imp.Sources[0]
	if len(src.Versions) > 0 {
		klog.Warningf("crates/_imports.cue: crate %q: sources[].versions is ignored; narrow the crate's lines with crates.%s.lines in %s",
			imp.Crate, imp.Crate, MetadataCUEFileName)
	}
	imp.Registry, imp.Version, imp.Sources = src.Registry, src.Version, nil
	return nil
}

// refuseUnknownImportFields refuses a field no imports[] entry has, at any
// depth, naming it: a misspelt field would otherwise be dropped, and with it
// what it decides, such as where the crate runs.
func refuseUnknownImportFields(val cue.Value) error {
	imports := val.LookupPath(cue.ParsePath("imports"))
	if !imports.Exists() {
		return nil
	}
	data, err := imports.MarshalJSON()
	if err != nil {
		return fmt.Errorf("decode crates/_imports.cue: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var entries []rawCrateImport
	if err := dec.Decode(&entries); err != nil {
		return fmt.Errorf("crates/_imports.cue: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// parseCrateImports parses a crates/_imports.cue file's contents into its
// CrateImport entries. _imports.cue is evaluated as literal CUE data only, with
// no context.* or parameter.* expressions.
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
	if err := refuseUnknownImportFields(val); err != nil {
		return nil, err
	}

	imports := make([]CrateImport, 0, len(raw.Imports))
	for _, imp := range raw.Imports {
		if imp.Crate == "" {
			return nil, fmt.Errorf("crates/_imports.cue: import missing required field \"crate\"")
		}
		if err := legacyImport(&imp); err != nil {
			return nil, err
		}
		enabled := true
		if imp.Enabled != nil {
			enabled = *imp.Enabled
		}
		where := fmt.Sprintf("crates/_imports.cue crate %q", imp.Crate)
		if err := checkAddress("", imp.OCI, imp.Git, imp.Registry, where); err != nil {
			return nil, err
		}
		if imp.Modules != nil {
			modules, err := moduleLines(imp)
			if err != nil {
				return nil, err
			}
			imports = append(imports, CrateImport{Crate: imp.Crate, Enabled: enabled, Modules: modules})
			continue
		}
		if err := naming.CheckVersion(imp.Version, where); err != nil {
			return nil, err
		}
		place, err := importPlacement(imp.Crate, imp.RuntimeClusters)
		if err != nil {
			return nil, err
		}
		imports = append(imports, CrateImport{
			Crate:           imp.Crate,
			Enabled:         enabled,
			Registry:        imp.Registry,
			Version:         imp.Version,
			RuntimeClusters: place,
		})
	}
	return imports, nil
}

// moduleLines reads an entry's modules: each a definition module installed
// as the line it is keyed by. The entry then has no registry, version or
// runtimeClusters of its own.
func moduleLines(imp rawCrateImport) (map[string]crate.Source, error) {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("crates/_imports.cue: crate %q: %s", imp.Crate, fmt.Sprintf(format, args...))
	}
	if imp.Registry != "" || imp.Version != "" {
		return nil, fail("an import with modules has no registry or version of its own; set them on each module")
	}
	if imp.RuntimeClusters != nil {
		return nil, fail("runtimeClusters has no effect on modules; a module installs definitions only, which stay on the hub")
	}
	if len(imp.Modules) == 0 {
		return nil, fail("modules is empty; name a module for at least one line")
	}
	lines := make(map[string]crate.Source, len(imp.Modules))
	for _, line := range sortedKeys(imp.Modules) {
		src := imp.Modules[line]
		if !naming.IsValidAPIVersion(line) {
			return nil, fail("modules.%s: %q is not a line, it must match %s", line, line, naming.APIVersionPattern())
		}
		where := fmt.Sprintf("crates/_imports.cue crate %q modules.%s", imp.Crate, line)
		if err := checkAddress("", src.OCI, src.Git, src.Registry, where); err != nil {
			return nil, err
		}
		mod := crate.Source{Name: src.Name, Version: src.Version, Registry: src.Registry}
		if err := crate.ValidateSource(mod, "crates/_imports.cue modules."+line); err != nil {
			return nil, fail("%v", err)
		}
		lines[line] = mod
	}
	return lines, nil
}

// importPlacement checks one entry's runtimeClusters field. fromPolicy cannot
// be mixed with a literal field, and a literal one must pass the same check
// the crate provider applies to the component property, so a bad entry fails
// the addon load instead of the later crate render.
func importPlacement(crate string, raw *rawPlacement) (*ImportPlacement, error) {
	if raw == nil {
		return nil, nil
	}
	if raw.FromPolicy != "" {
		if raw.Clusters != nil || raw.ClusterLabelSelector != nil || raw.AllowEmpty != nil {
			return nil, fmt.Errorf("crates/_imports.cue: crate %q: runtimeClusters.fromPolicy cannot be combined with clusters, clusterLabelSelector or allowEmpty", crate)
		}
		return &ImportPlacement{FromPolicy: raw.FromPolicy}, nil
	}
	place := &ImportPlacement{Clusters: raw.Clusters, ClusterLabelSelector: raw.ClusterLabelSelector}
	if raw.AllowEmpty != nil {
		place.AllowEmpty = *raw.AllowEmpty
	}
	if err := placement.ValidateField("runtimeClusters", place.policyPlacement()); err != nil {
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
// runtimeClusters.fromPolicy names. installed maps each crate to the name of the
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
		if !imp.Enabled || imp.Modules != nil {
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
		if skip := naming.SkippedLines(lines); skip != nil {
			properties["skipLines"] = skip
		}
		if deprecated != nil {
			properties["deprecatedLines"] = deprecated
		}
		if params := addon.Plan.CrateParameters(imp.Crate); params != nil {
			properties["parameters"] = params
		}
		place, err := cratePlacement(addon.Name, importSource(imp.Crate), imp.RuntimeClusters, policies)
		if err != nil {
			return nil, err
		}
		properties["runtimeClusters"] = placement.TopologyProperties(*place)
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
		return resolvePlacement(src, own, policies)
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
		if err := placement.ValidateField("the policy", resolved); err != nil {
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
	// field is the fromPolicy field as the crate's author writes it.
	field string
	// howToName says how the crate names one of several topology policies.
	howToName string
}

// importSource is an import's placement in crates/_imports.cue.
func importSource(crate string) placementSource {
	return placementSource{crate: crate, prefix: fmt.Sprintf("%s: crate %q", CratesImportsFileName, crate),
		field: "runtimeClusters.fromPolicy", howToName: "runtimeClusters.fromPolicy in " + CratesImportsFileName}
}

// inlineSource is an inline crate's placement in its own _crate.cue.
func inlineSource(crate string) placementSource {
	file := fmt.Sprintf("%s/%s/_crate.cue", CratesDirName, crate)
	return placementSource{crate: crate, prefix: file, field: "runtimeClusters.fromPolicy", howToName: "runtimeClusters: fromPolicy in " + file}
}

// hubPlacement selects the hub alone.
func hubPlacement() *v1alpha1.Placement {
	return &v1alpha1.Placement{Clusters: []string{pkgmulticluster.Local}}
}

// resolvePlacement returns a crate's own placement. A literal placement is
// used as it is. fromPolicy copies the named topology policy's placement.
// src names the field in each error.
func resolvePlacement(src placementSource, place *ImportPlacement, policies []v1beta1.AppPolicy) (*v1alpha1.Placement, error) {
	if place.FromPolicy == "" {
		return place.policyPlacement(), nil
	}
	idx := slices.IndexFunc(policies, func(p v1beta1.AppPolicy) bool { return p.Name == place.FromPolicy })
	if idx < 0 {
		return nil, fmt.Errorf("%s: %s %q: no such policy", src.prefix, src.field, place.FromPolicy)
	}
	pol := policies[idx]
	if pol.Type != v1alpha1.TopologyPolicyType {
		return nil, fmt.Errorf("%s: %s %q is a %s policy, not topology", src.prefix, src.field, place.FromPolicy, pol.Type)
	}
	resolved, err := topologyPlacement(pol)
	if err == nil {
		err = placement.ValidateField("the policy", resolved)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %s %q: %w", src.prefix, src.field, place.FromPolicy, err)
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
