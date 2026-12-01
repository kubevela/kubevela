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
	"path/filepath"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/runtime"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate"
	craterender "github.com/oam-dev/kubevela/pkg/crate/service"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// readInlineCratesDir groups every crates/<name>/... item (everything
// under crates/ except crates/_imports.cue, which its own exact-path
// pattern already claims) by crate name, builds an in-memory crate.MapFS
// per group (the same fs.FS type the external OCI fetch path builds), and
// parses each group as an inline crate -- read from the addon's own bundled
// files via reader, no registry, no fetch. Every immediate subdirectory of
// crates/ is expected to be an inline crate; one with no _crate.cue at
// its root is a packaging mistake, not a legitimately-unrelated folder,
// so it fails --the same way the external path's ParseCrate/
// ParseCrateDir already fails loudly on a tree missing _crate.cue.
//
// rootPath is the addon's name: every real reader's RelativePath is rooted at
// it ("<addon>/crates/<name>/..."), the same rootPath GetPatternFromItem
// matches against. Pass "" for a reader whose paths are already addon-relative.
func readInlineCratesDir(a *InstallPackage, reader AsyncReader, items []Item, rootPath string) error {
	groups := map[string]craterender.MapFS{}
	var order []string

	for _, it := range items {
		readPath := reader.RelativePath(it)
		addonRel := filepath.ToSlash(readPath)
		if rootPath != "" {
			addonRel = strings.TrimPrefix(addonRel, rootPath+"/")
		}
		rel := strings.TrimPrefix(addonRel, CratesDirName+"/")
		if rel == addonRel {
			continue // not under crates/ at all; should not happen given the pattern match
		}
		sep := strings.IndexByte(rel, '/')
		if sep < 0 {
			// A file directly under crates/ with no subdirectory. The only
			// such file (_imports.cue) is claimed by its own pattern before
			// this one ever sees it, so anything reaching here is unexpected;
			// ignore rather than guess at its meaning.
			continue
		}
		name, inner := rel[:sep], rel[sep+1:]
		if inner == "" {
			continue // a bare directory marker, no file beneath it
		}

		fsys, ok := groups[name]
		if !ok {
			fsys = craterender.MapFS{}
			groups[name] = fsys
			order = append(order, name)
		}
		data, err := reader.ReadFile(readPath)
		if err != nil {
			return fmt.Errorf("read inline crate %q file %s: %w", name, readPath, err)
		}
		fsys[inner] = []byte(data)
	}

	for _, name := range order {
		fsys := groups[name]
		if _, ok := fsys["_crate.cue"]; !ok {
			return fmt.Errorf("crates/%s: missing _crate.cue; every directory directly under "+
				"crates/ must be an inline crate (external references belong in "+
				"crates/_imports.cue instead)", name)
		}
		parsed, err := crate.ParseCrate(fsys)
		if err != nil {
			return fmt.Errorf("parse inline crate %q: %w", name, err)
		}
		a.InlineCrates = append(a.InlineCrates, parsed)
	}
	return nil
}

// crateDeclaredBy returns, for every crate name declared anywhere in the
// addon -- a hand-written type: crate component, an inline
// crates/<name>/, or a crates/_imports.cue entry -- every place that
// declares it. A disabled import declares nothing: it will not render, so it
// cannot collide with anything either.
func crateDeclaredBy(existingComponents []common2.ApplicationComponent, imports []CrateImport, inline []*crate.Crate) map[string][]string {
	declaredBy := map[string][]string{}
	for _, c := range existingComponents {
		if c.Type != "crate" {
			continue
		}
		name := c.Name
		if c.Properties != nil {
			var props struct {
				Crate string `json:"crate"`
			}
			if err := json.Unmarshal(c.Properties.Raw, &props); err == nil && props.Crate != "" {
				name = props.Crate
			}
		}
		declaredBy[name] = append(declaredBy[name], fmt.Sprintf("hand-written component %q", c.Name))
	}
	for _, imp := range imports {
		if !imp.Enabled {
			continue
		}
		declaredBy[imp.Crate] = append(declaredBy[imp.Crate], "crates/_imports.cue")
	}
	for _, inlineCrate := range inline {
		declaredBy[inlineCrate.Name] = append(declaredBy[inlineCrate.Name], fmt.Sprintf("inline crate \"crates/%s\"", inlineCrate.Name))
	}
	return declaredBy
}

// checkCrateNameCollisions fails on the first crate name declared in more
// than one place. No source silently wins over another: a name claimed
// twice is a packaging mistake, not an intentional override.
func checkCrateNameCollisions(declaredBy map[string][]string) error {
	names := make([]string, 0, len(declaredBy))
	for name := range declaredBy {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		sources := declaredBy[name]
		if len(sources) > 1 {
			return fmt.Errorf("crate %q is declared more than once: %s", name, strings.Join(sources, ", "))
		}
	}
	return nil
}

// CrateDecider settles a crate's enabled conditions, as crate.Decide does
// with the installer's inputs bound.
type CrateDecider func(*crate.Crate) (*crate.Crate, error)

// RenderInlineCrateComponents builds one type: k8s-objects ApplicationComponent
// per inline crate bundled in the addon (crates/<name>/_crate.cue), each
// wrapping the already-rendered owned Application as its single literal
// object. There is no registry to defer to for an inline crate, so it is
// parsed and rendered once, here, in Go, rather than lazily inside a
// type: crate component's own CueX render -- the same RenderApplication
// call the external path eventually reaches, just invoked eagerly instead of
// through the CueX provider. Every emitted component depends on every name
// in resourceComponentNames, so a crate's XRD/Compositions never apply
// before the addon's own operators and CRDs are healthy, the same ordering
// rule RenderCrateComponents already applies to external imports.
//
// namespace is the namespace of the Application that installs the addon, where
// the crates' definitions install; empty means vela-system.
//
// policies are the rendered addon Application's own policies. Each inline
// crate goes where the topology policy its _crate.cue names with
// placement.fromPolicy selects, else where the addon goes, as an imported
// crate does; see cratePlacement. A module import
// installs definitions only, which stay on the hub.
//
// decide settles each inline crate's enabled conditions and the addon's line
// selection before it renders. Nil renders a crate only if it has no
// conditions.
//
// installed maps each crate to the name of the component the installed addon
// Application installs it with.
//
// An enabled crates/_imports.cue entry of modules renders
// here too, as the crate its ModuleCrate describes. resolve fetches the
// modules the crates' lines name, before decide runs; nil fetches none, so a
// crate with a line naming one fails, naming the module.
func RenderInlineCrateComponents(addon *InstallPackage, existingComponents []common2.ApplicationComponent, resourceComponentNames []string, namespace string, policies []v1beta1.AppPolicy, decide CrateDecider, installed map[string]string, resolve CrateResolver) ([]common2.ApplicationComponent, error) {
	crates := append([]*crate.Crate{}, addon.InlineCrates...)
	inline := len(crates)
	for _, imp := range addon.Imports {
		if imp.Enabled && imp.Modules != nil {
			crates = append(crates, imp.ModuleCrate(addon.Version))
		}
	}
	if len(crates) == 0 {
		return nil, nil
	}
	if resolve == nil {
		resolve = NewCrateResolver(context.Background(), nil, nil)
	}
	declaredBy := crateDeclaredBy(existingComponents, addon.Imports, addon.InlineCrates)
	if err := checkCrateNameCollisions(declaredBy); err != nil {
		return nil, err
	}

	usedNames := make(map[string]bool, len(existingComponents))
	for _, c := range existingComponents {
		usedNames[c.Name] = true
	}

	var comps []common2.ApplicationComponent
	for i, inlineCrate := range crates {
		var place *v1alpha1.Placement
		if i < inline {
			var err error
			var own *ImportPlacement
			if inlineCrate.FromPolicy != "" {
				own = &ImportPlacement{FromPolicy: inlineCrate.FromPolicy}
			}
			if place, err = cratePlacement(addon.Name, inlineSource(inlineCrate.Name), own, policies); err != nil {
				return nil, err
			}
		}
		toRender, err := resolve(inlineCrate)
		if err != nil {
			return nil, fmt.Errorf("render inline crate %q for addon %q: %w", inlineCrate.Name, addon.Name, err)
		}
		if decide != nil {
			decided, err := decide(toRender)
			if err != nil {
				return nil, fmt.Errorf("decide inline crate %q for addon %q: %w", inlineCrate.Name, addon.Name, err)
			}
			toRender = decided
		}
		app, err := craterender.RenderApplication(toRender, namespace, place)
		if err != nil {
			return nil, fmt.Errorf("render inline crate %q for addon %q: %w", inlineCrate.Name, addon.Name, err)
		}
		// Healthy once the crate's Application reports Ready, which it does
		// when every tier is healthy. Strict, so the moment before its first
		// status write does not read as ready.
		raw, err := json.Marshal(map[string]interface{}{
			"objects": []interface{}{app},
			"kstatus": map[string]interface{}{"enabled": true, "strict": true},
		})
		if err != nil {
			return nil, fmt.Errorf("render inline crate %q for addon %q: %w", inlineCrate.Name, addon.Name, err)
		}
		componentName, err := crateComponentName(addon.Name, inlineCrate.Name, installed, usedNames)
		if err != nil {
			return nil, err
		}
		comps = append(comps, common2.ApplicationComponent{
			Name:       componentName,
			Type:       "k8s-objects",
			Properties: &runtime.RawExtension{Raw: raw},
			DependsOn:  append([]string{}, resourceComponentNames...),
		})
		usedNames[componentName] = true
	}
	return comps, nil
}

// CrateResolver compiles a DefKit crate's Go lines and fetches the modules a
// crate's lines name, returning the crate with their definitions as the
// lines'.
type CrateResolver func(*crate.Crate) (*crate.Crate, error)

// NewCrateResolver compiles a DefKit crate through compile and resolves a
// crate's line sources through fetch. A nil fetch leaves a crate without
// sources as it is and fails one with any, naming the module; a nil compile
// does the same for a DefKit crate.
func NewCrateResolver(ctx context.Context, fetch crate.ModuleFetcher, compile crate.DefKitCompiler) CrateResolver {
	return func(c *crate.Crate) (*crate.Crate, error) {
		compiled, err := crate.ResolveDefKit(ctx, c, compile)
		if err != nil {
			return nil, err
		}
		return crate.ResolveSources(ctx, compiled, fetch)
	}
}

// HubReader reads what deciding a crate and checking its requirements need of
// the hub: the cluster a condition reads as context.cluster, and the facts
// requirements are checked against.
type HubReader func() (crate.Cluster, crate.Facts, error)

// NewCrateDecider settles an inline crate's enabled conditions over the
// parameters plan passes it, narrowed by the lines and members plan selects,
// with the lines and members it deprecates kept, then checks the
// requirements of the crate and of each line it installs. hub is read only
// for a crate with conditions or requirements. The crate reads its own
// parameters, the cluster and the read-only packages, never the addon's
// parameters: the addon computes the crate's from them. installed, when set,
// keeps what Applications use of the crate as the cluster holds it, as
// crate.KeepInstalled does.
func NewCrateDecider(ctx context.Context, namespace string, plan *Plan, hub HubReader, installed crate.InstalledReader) CrateDecider {
	decide := newCrateDecider(ctx, namespace, plan, hub)
	return func(c *crate.Crate) (*crate.Crate, error) {
		decided, err := decide(c)
		if err != nil || installed == nil {
			return decided, err
		}
		defs, err := installed(ctx, c.Name)
		if err != nil {
			return nil, err
		}
		return crate.KeepInstalled(decided, defs, oam.DeprecatedByCrate(c.Name, c.Version)), nil
	}
}

func newCrateDecider(ctx context.Context, namespace string, plan *Plan, hub HubReader) CrateDecider {
	return func(c *crate.Crate) (*crate.Crate, error) {
		lines, members := plan.CrateSelection(c.Name)
		params := plan.CrateParameters(c.Name)
		given := lines != nil || members != nil || params != nil
		if !c.NeedsDecide() && !given && !c.HasRequirements() {
			return c, nil
		}
		var cluster crate.Cluster
		var facts crate.Facts
		if c.NeedsDecide() || c.HasRequirements() {
			var err error
			if cluster, facts, err = hub(); err != nil {
				return nil, err
			}
		}
		decided := c
		if c.NeedsDecide() || given {
			var err error
			in := crate.Install{Namespace: namespace, Parameters: params, Lines: lines, Definitions: members, Deprecated: plan.CrateDeprecated(c.Name),
				DeprecatedDefinitions: plan.CrateDeprecatedDefinitions(c.Name), Cluster: cluster}
			if decided, err = crate.Decide(ctx, c, in, velacuex.ConditionCompiler.Get()); err != nil {
				return nil, err
			}
		}
		if decided.HasRequirements() {
			if err := crate.CheckRequirements(decided, facts); err != nil {
				return nil, err
			}
		}
		return decided, nil
	}
}
