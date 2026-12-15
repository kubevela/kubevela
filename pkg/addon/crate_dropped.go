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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// KeptCrate is a crate the installed addon Application installs that this
// version of the addon does not, neither imported nor inline, kept while
// Applications use it: the lines they use stay installed, deprecated, with
// the crate-level auxiliary objects, and the rest go. Once nothing uses it,
// it is not kept, and the crate Application is collected with all it
// installed.
type KeptCrate struct {
	Name string `json:"name"`
	// ComponentName is the name of the installed addon Application's
	// component that installs it.
	ComponentName string `json:"componentName"`
	// Imported are the properties of the type: crate component that keeps
	// an imported crate: the installed component's, at the version the crate
	// Application installed, with only the lines in use. Nil for an inline
	// crate.
	Imported map[string]interface{} `json:"imported,omitempty"`
	// Inline is what is kept of an inline crate, read from the cluster, since
	// the addon no longer carries its source. Nil for an imported crate.
	Inline *crate.Crate `json:"inline,omitempty"`
	// Placement is where the installed crate Application of an inline crate
	// put its runtime objects, so they stay there; nil when it records none,
	// as a flat crate Application, which installs on the hub, does not.
	Placement *v1alpha1.Placement `json:"placement,omitempty"`
}

// keepDroppedCrates sets pkg.KeptCrates to the crates the installed addon
// Application installs that pkg does not and Applications on cli's cluster
// use, and records the lines kept of each on pkg's plan, as
// KeepCrateLinesUsed records those of a crate pkg still installs. A line is
// kept whole while any of its definitions is used.
func keepDroppedCrates(ctx context.Context, cli client.Client, pkg *InstallPackage) error {
	pkg.KeptCrates = nil
	app, err := FetchAddonRelatedApp(ctx, cli, pkg.Name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("read the installed addon Application of addon %s: %w", pkg.Name, err)
	}
	installs := crateComponentsOf(app)
	if len(installs) == 0 {
		return nil
	}
	installing := map[string]bool{}
	for _, c := range pkg.InlineCrates {
		installing[c.Name] = true
	}
	for _, imp := range pkg.Imports {
		if imp.Enabled {
			installing[imp.Crate] = true
		}
	}
	var users map[string][]types.NamespacedName
	by := oam.DeprecatedByAddon(pkg.Name, pkg.Version)
	for _, name := range sortedKeys(installs) {
		if installing[name] {
			continue
		}
		comp := componentNamed(app, installs[name])
		if comp == nil {
			continue
		}
		defs, err := crateDefinitions(ctx, cli, client.MatchingLabels{velatypes.LabelDefinitionCrate: name})
		if err != nil {
			return err
		}
		if len(defs) == 0 {
			continue
		}
		if users == nil {
			if users, err = definitionUsers(ctx, cli); err != nil {
				return err
			}
		}
		lines := usedCrateLines(defs, users)
		if len(lines) == 0 {
			continue
		}
		kept := KeptCrate{Name: name, ComponentName: comp.Name}
		switch comp.Type {
		case "crate":
			if kept.Imported, err = keptImportProperties(ctx, cli, name, comp, lines, by); err != nil {
				return err
			}
		case "k8s-objects":
			if kept.Inline, kept.Placement, err = keptInlineCrate(ctx, cli, name, comp, by); err != nil {
				return err
			}
			if kept.Inline == nil {
				continue
			}
		default:
			continue
		}
		pkg.KeptCrates = append(pkg.KeptCrates, kept)
		if pkg.Plan != nil {
			if pkg.Plan.Crates == nil {
				pkg.Plan.Crates = map[string]CratePlan{}
			}
			cp := pkg.Plan.Crates[name]
			cp.DeprecatedLines = map[string]string{}
			for line, l := range lines {
				cp.DeprecatedLines[line] = l.deprecatedBy
				if cp.DeprecatedLines[line] == "" {
					cp.DeprecatedLines[line] = by
				}
			}
			pkg.Plan.Crates[name] = cp
		}
	}
	return nil
}

// usedCrateLine is a line of a crate in use: the deprecated-by of the
// earliest version that deprecated any of its definitions in use, empty
// when none has, and whether one in use is deprecated by none, so the crate
// installed it itself.
type usedCrateLine struct {
	deprecatedBy string
	fresh        bool
}

// usedCrateLines are the lines of an installed crate's definitions defs
// that users use any of.
func usedCrateLines(defs []unstructured.Unstructured, users map[string][]types.NamespacedName) map[string]usedCrateLine {
	out := map[string]usedCrateLine{}
	for i := range defs {
		d := &defs[i]
		line := d.GetLabels()[velatypes.LabelDefinitionCrateAPIVersion]
		if line == "" || len(users[d.GetKind()+"/"+d.GetName()]) == 0 {
			continue
		}
		l := out[line]
		if v := d.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy]; v == "" {
			l.fresh = true
		} else if l.deprecatedBy == "" || deprecatedBefore(v, l.deprecatedBy) {
			l.deprecatedBy = v
		}
		out[line] = l
	}
	return out
}

// keptImportProperties are the properties of the type: crate component
// that keeps the lines of the imported crate name in use: comp's, pinned to
// the version the crate Application installed, with every line off but
// those. A line with a definition in use that no version deprecated is one
// the crate installed itself, so it is kept as a deprecated line, by the
// earliest version that deprecated another of its definitions in use, else
// by; a line all of whose definitions in use are deprecated is kept by the
// crate render as it keeps any used line it would leave out, with the
// deprecated-by they have.
func keptImportProperties(ctx context.Context, cli client.Client, name string, comp *common2.ApplicationComponent, lines map[string]usedCrateLine, by string) (map[string]interface{}, error) {
	props := map[string]interface{}{}
	if comp.Properties != nil && len(comp.Properties.Raw) > 0 {
		if err := json.Unmarshal(comp.Properties.Raw, &props); err != nil {
			return nil, fmt.Errorf("read the component %s that installs crate %s: %w", comp.Name, name, err)
		}
	}
	for _, k := range []string{"onlyLines", "skipLines", "deprecatedLines", "lines"} {
		delete(props, k)
	}
	props["crate"] = name
	props["onlyLines"] = []string{}
	deprecated := map[string]string{}
	for line, l := range lines {
		if !l.fresh {
			continue
		}
		deprecated[line] = l.deprecatedBy
		if deprecated[line] == "" {
			deprecated[line] = by
		}
	}
	if len(deprecated) > 0 {
		props["deprecatedLines"] = deprecated
	}
	crateApp, err := crateApplicationOf(ctx, cli, name)
	if err != nil {
		return nil, err
	}
	if crateApp != nil {
		if v := crateApp.GetAnnotations()[velatypes.AnnoCrateVersion]; v != "" {
			props["version"] = v
		}
	}
	return props, nil
}

// keptInlineCrate is what is kept of the inline crate name that comp, a
// k8s-objects component holding its crate Application, installs: the lines
// Applications use, as the cluster holds them, and the crate-level auxiliary
// objects comp installs, with where its runtime objects went. Nil when
// nothing of it is in use.
func keptInlineCrate(ctx context.Context, cli client.Client, name string, comp *common2.ApplicationComponent, by string) (*crate.Crate, *v1alpha1.Placement, error) {
	if comp.Properties == nil {
		return nil, nil, nil
	}
	var props struct {
		Objects []map[string]interface{} `json:"objects"`
	}
	if err := json.Unmarshal(comp.Properties.Raw, &props); err != nil {
		return nil, nil, fmt.Errorf("read the component %s that installs crate %s: %w", comp.Name, name, err)
	}
	if len(props.Objects) != 1 {
		return nil, nil, nil
	}
	crateApp := props.Objects[0]
	held, err := ClusterInstalledCrate(cli)(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	meta, _ := crateApp["metadata"].(map[string]interface{})
	annotations, _ := meta["annotations"].(map[string]interface{})
	version, _ := annotations[velatypes.AnnoCrateVersion].(string)
	kept := crate.KeepDropped(name, version, crateservice.InstalledCrateAuxiliary(crateApp, name), held, by)
	if kept == nil {
		return nil, nil, nil
	}
	return kept, crateservice.InstalledPlacement(crateApp), nil
}

// crateApplicationOf is the crate Application of crate name, nil
// when there is none.
func crateApplicationOf(ctx context.Context, cli client.Client, name string) (*v1beta1.Application, error) {
	app := &v1beta1.Application{}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "crate-" + name}, app); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the crate Application of crate %s: %w", name, err)
	}
	return app, nil
}

// componentNamed is app's component called name, nil when it has none.
func componentNamed(app *v1beta1.Application, name string) *common2.ApplicationComponent {
	for i := range app.Spec.Components {
		if app.Spec.Components[i].Name == name {
			return &app.Spec.Components[i]
		}
	}
	return nil
}

// RenderKeptCrateComponents builds the component that keeps each of
// addon.KeptCrates, named as the installed addon Application names it: a
// type: crate component for an imported crate, and a k8s-objects component
// holding the crate Application for an inline one, which installs its
// definitions in namespace and its runtime objects where its installed crate
// Application put them. A crate a component of existingComponents installs
// is not kept, since that component installs it. Each depends on every name
// in resourceComponentNames, as the crate components of the addon do.
func RenderKeptCrateComponents(addon *InstallPackage, existingComponents []common2.ApplicationComponent, resourceComponentNames []string, namespace string) ([]common2.ApplicationComponent, error) {
	if len(addon.KeptCrates) == 0 {
		return nil, nil
	}
	declared := crateComponentsOf(&v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: existingComponents}})
	used := make(map[string]bool, len(existingComponents))
	for _, c := range existingComponents {
		used[c.Name] = true
	}
	var comps []common2.ApplicationComponent
	for _, k := range addon.KeptCrates {
		if _, ok := declared[k.Name]; ok {
			continue
		}
		if used[k.ComponentName] {
			return nil, fmt.Errorf("addon %s: component %q is the name of the component that keeps crate %s, which Applications still use; give the addon's own component another name", addon.Name, k.ComponentName, k.Name)
		}
		comp := common2.ApplicationComponent{Name: k.ComponentName, DependsOn: slices.Clone(resourceComponentNames)}
		var props interface{}
		switch {
		case k.Imported != nil:
			comp.Type = "crate"
			props = k.Imported
		case k.Inline != nil:
			app, err := crateservice.RenderApplication(k.Inline, namespace, k.Placement)
			if err != nil {
				return nil, fmt.Errorf("render crate %s, kept while Applications use it, for addon %s: %w", k.Name, addon.Name, err)
			}
			comp.Type = "k8s-objects"
			props = map[string]interface{}{
				"objects": []interface{}{app},
				"kstatus": map[string]interface{}{"enabled": true, "strict": true},
			}
		default:
			continue
		}
		raw, err := json.Marshal(props)
		if err != nil {
			return nil, fmt.Errorf("render crate %s, kept while Applications use it, for addon %s: %w", k.Name, addon.Name, err)
		}
		comp.Properties = &runtime.RawExtension{Raw: raw}
		comps = append(comps, comp)
		used[comp.Name] = true
	}
	return comps, nil
}
