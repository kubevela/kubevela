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
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// CratesRemovedBy are the crates deleting app removes, sorted, with every
// Application the delete takes with it on the way, app included. Deleting
// an Application deletes what it dispatched, so app removes the crates
// whose crate Applications it dispatched and those of the addon
// Applications it dispatched; an addon's own Application removes the
// crates whose crate Applications it dispatched. A crate Application whose
// dispatching Application still exists is not the top of that chain:
// deleting one removes nothing here, since that Application restores it.
// One with no such Application removes its own crate.
func CratesRemovedBy(ctx context.Context, cli client.Reader, app *v1beta1.Application) ([]string, map[types.NamespacedName]bool, error) {
	chain := map[types.NamespacedName]bool{{Namespace: app.Namespace, Name: app.Name}: true}
	if isCrateApplication(app) {
		restored, err := dispatcherExists(ctx, cli, app)
		if err != nil || restored {
			return nil, chain, err
		}
		return []string{app.Labels[velatypes.LabelDefinitionCrate]}, chain, nil
	}
	crates := map[string]bool{}
	addons := []*v1beta1.Application{}
	if app.Namespace == velatypes.DefaultKubeVelaNS && app.Labels[oam.LabelAddonName] != "" {
		addons = append(addons, app)
	}
	dispatched, err := dispatchedApplications(ctx, cli, app)
	if err != nil {
		return nil, nil, err
	}
	for i := range dispatched {
		d := &dispatched[i]
		switch {
		case d.Labels[velatypes.LabelDefinitionCrate] != "":
			crates[d.Labels[velatypes.LabelDefinitionCrate]] = true
			chain[types.NamespacedName{Namespace: d.Namespace, Name: d.Name}] = true
		case d.Labels[oam.LabelAddonName] != "":
			addons = append(addons, d)
			chain[types.NamespacedName{Namespace: d.Namespace, Name: d.Name}] = true
		}
	}
	for _, a := range addons {
		if a == app {
			continue
		}
		own, err := dispatchedApplications(ctx, cli, a)
		if err != nil {
			return nil, nil, err
		}
		for i := range own {
			if name := own[i].Labels[velatypes.LabelDefinitionCrate]; name != "" {
				crates[name] = true
				chain[types.NamespacedName{Namespace: own[i].Namespace, Name: own[i].Name}] = true
			}
		}
	}
	return sortedKeys(crates), chain, nil
}

// isCrateApplication reports whether app is a crate Application: one in the
// system namespace labelled with its crate. A label alone is anyone's to
// write elsewhere.
func isCrateApplication(app *v1beta1.Application) bool {
	return app.Namespace == velatypes.DefaultKubeVelaNS && app.Labels[velatypes.LabelDefinitionCrate] != ""
}

// dispatcherExists reports whether the Application app's dispatch labels
// name exists, which restores app once it is deleted.
func dispatcherExists(ctx context.Context, cli client.Reader, app *v1beta1.Application) (bool, error) {
	name, namespace := app.Labels[oam.LabelAppName], app.Labels[oam.LabelAppNamespace]
	if name == "" || namespace == "" {
		return false, nil
	}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &v1beta1.Application{}); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("read Application %s/%s, which dispatched %s/%s: %w", namespace, name, app.Namespace, app.Name, err)
	}
	return true, nil
}

// dispatchedApplications are the Applications in the system namespace that
// app dispatched, read from the labels the controller stamps on everything
// it dispatches.
func dispatchedApplications(ctx context.Context, cli client.Reader, app *v1beta1.Application) ([]v1beta1.Application, error) {
	list := &v1beta1.ApplicationList{}
	if err := cli.List(ctx, list, client.InNamespace(velatypes.DefaultKubeVelaNS),
		client.MatchingLabels{oam.LabelAppName: app.Name, oam.LabelAppNamespace: app.Namespace}); err != nil {
		return nil, fmt.Errorf("list the Applications %s/%s dispatched: %w", app.Namespace, app.Name, err)
	}
	return list.Items, nil
}

// CrateDefinitionUse is an installed definition of a crate and the
// Applications using it.
type CrateDefinitionUse struct {
	DefinitionRef
	// Type is how Applications write it, <crate>/<line>/<name>.
	Type   string
	UsedBy []types.NamespacedName
}

// CrateDefinitionUses are the installed definitions of crates that
// Applications other than those in skip use, each with those
// Applications, sorted by type.
func CrateDefinitionUses(ctx context.Context, cli client.Client, crates []string, skip map[types.NamespacedName]bool) ([]CrateDefinitionUse, error) {
	var users map[string][]types.NamespacedName
	var out []CrateDefinitionUse
	for _, name := range crates {
		defs, err := crateDefinitions(ctx, cli, client.MatchingLabels{velatypes.LabelDefinitionCrate: name})
		if err != nil {
			return nil, err
		}
		if len(defs) == 0 {
			continue
		}
		if users == nil {
			if users, err = definitionUsers(ctx, cli); err != nil {
				return nil, err
			}
		}
		for i := range defs {
			d := &defs[i]
			var usedBy []types.NamespacedName
			for _, u := range users[d.GetKind()+"/"+d.GetName()] {
				if !skip[u] {
					usedBy = append(usedBy, u)
				}
			}
			if len(usedBy) > 0 {
				out = append(out, CrateDefinitionUse{DefinitionRef: DefinitionRef{Kind: d.GetKind(), Name: d.GetName()}, Type: crateTypeOf(d), UsedBy: usedBy})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out, nil
}

// CrateRemovalRefusal says why deleting Application app, which removes
// crates whose definitions uses lists, is refused, and how to go ahead.
func CrateRemovalRefusal(app types.NamespacedName, crates []string, uses []CrateDefinitionUse) string {
	parts := make([]string, 0, len(uses))
	for _, u := range uses {
		names := make([]string, 0, len(u.UsedBy))
		for _, a := range u.UsedBy {
			names = append(names, a.String())
		}
		parts = append(parts, fmt.Sprintf("%s (used by %s)", u.Type, strings.Join(names, ", ")))
	}
	noun := "crate"
	if len(crates) > 1 {
		noun = "crates"
	}
	return fmt.Sprintf("deleting Application %s removes %s %s, with its definitions and CRDs, and so every custom resource of those kinds, while Applications still use them: %s; "+
		"move those Applications off these definitions or delete them first, or annotate Application %s with %s=\"true\" to delete it anyway",
		app, noun, strings.Join(crates, ", "), strings.Join(parts, "; "), app, oam.AnnotationAllowInUseRemoval)
}
