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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

// AnnotationAddonPlan records, on the addon's Application, the plan it was
// last enabled or upgraded with.
const AnnotationAddonPlan = "addons.oam.dev/plan"

// planAddon looks up the APIs metadata.cue declares, reusing what this
// install already found, and plans the addon with the installer's
// arguments.
func (h *Installer) planAddon(ctx context.Context, addon *InstallPackage) (*Plan, error) {
	var apis map[string]bool
	if addon.Conditions != nil && len(addon.Conditions.APIs) > 0 {
		if h.apis == nil {
			h.apis = map[string]bool{}
		}
		var err error
		if apis, err = discoverAPIs(h.cli.RESTMapper(), addon.Conditions.APIs, h.apis); err != nil {
			return nil, fmt.Errorf("addon %s: %w", addon.Name, err)
		}
	}
	return PlanAddon(ctx, addon, h.args, apis)
}

// discoverAPIs reports whether each declared API kind is served, at any
// version. known holds results found earlier in the same install, and
// gains the new ones.
func discoverAPIs(mapper meta.RESTMapper, decls map[string]APIRef, known map[string]bool) (map[string]bool, error) {
	out := map[string]bool{}
	for _, name := range sortedKeys(decls) {
		if served, ok := known[name]; ok {
			out[name] = served
			continue
		}
		ref := decls[name]
		mappings, err := mapper.RESTMappings(schema.GroupKind{Group: ref.Group, Kind: ref.Kind})
		switch {
		case err == nil:
			out[name] = len(mappings) > 0
		case meta.IsNoMatchError(err):
			out[name] = false
		default:
			return nil, fmt.Errorf("look up system.apis.%s (%s): %w", name, groupKind(ref), err)
		}
		known[name] = out[name]
	}
	return out, nil
}

func groupKind(ref APIRef) string {
	return schema.GroupKind{Group: ref.Group, Kind: ref.Kind}.String()
}

// plannedDependencies are the dependencies an enable installs.
func plannedDependencies(plan *Plan) []*Dependency {
	out := make([]*Dependency, 0, len(plan.Dependencies))
	for _, d := range plan.Dependencies {
		out = append(out, &Dependency{Name: d.Name, Version: d.Version})
	}
	return out
}

// checkConditionalRequirements checks each metadata.cue requirement that
// applies; the metadata.yaml floor is checked on its own, as for every
// addon.
func (h *Installer) checkConditionalRequirements(addon *InstallPackage, plan *Plan) error {
	for _, r := range plan.Requirements {
		if r.From == MetadataFileName {
			continue
		}
		why := scenarioLabels(addon, r.Scenarios)
		if r.API != "" && !plan.APIs[r.API] {
			return fmt.Errorf("addon %s requires API %s (%s) for %s; the cluster does not serve it",
				addon.Name, r.API, groupKind(addon.Conditions.APIs[r.API]), why)
		}
		if r.Vela != "" || r.Kubernetes != "" {
			req := &SystemRequirements{VelaVersion: r.Vela, KubernetesVersion: r.Kubernetes}
			if err := checkAddonVersionMeetRequired(h.ctx, req, h.cli, h.dc); err != nil {
				return fmt.Errorf("addon %s requires %s for %s: %w", addon.Name, strings.TrimSuffix(r.String(), " ("+r.From+")"), why, err)
			}
		}
	}
	return nil
}

// scenarioLabels names scenarios as people read them: by label, else name.
func scenarioLabels(addon *InstallPackage, names []string) string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if s, ok := addon.Conditions.Scenarios[n]; ok && s.Label != "" {
			out = append(out, s.Label)
			continue
		}
		out = append(out, n)
	}
	return strings.Join(out, " or ")
}

// applyingDefinitions drops the definitions the plan leaves out.
func applyingDefinitions(plan *Plan, defs []*unstructured.Unstructured) []*unstructured.Unstructured {
	if plan == nil || len(plan.Definitions) == 0 {
		return defs
	}
	var kept []*unstructured.Unstructured
	for _, d := range defs {
		if !plan.skipsDefinition(definitionTypeName(d)) {
			kept = append(kept, d)
		}
	}
	return kept
}

// definitionTypeName is the name a definition is referred to by: Form 3
// for a crate-backed one whose identity checks out, its object name
// otherwise.
func definitionTypeName(d *unstructured.Unstructured) string {
	crateName, _, _ := unstructured.NestedString(d.Object, "spec", "crate")
	apiVersion, _, _ := unstructured.NestedString(d.Object, "spec", "apiVersion")
	if crateName == "" || apiVersion == "" {
		return d.GetName()
	}
	short, err := naming.CheckStamp(naming.StampFrom(crateName, apiVersion, d.GetName(), d.GetLabels(), d.GetAnnotations()))
	if err != nil {
		return d.GetName()
	}
	return crateName + "/" + apiVersion + "/" + short
}

// applyingSchemas drops the UI schemas of the definitions the plan leaves
// out. A schema is named <type>-uischema-<object name>; defs are the
// rendered definitions, which map an object name to the name the plan uses.
func applyingSchemas(plan *Plan, defs, schemas []*unstructured.Unstructured) []*unstructured.Unstructured {
	if plan == nil || len(plan.Definitions) == 0 {
		return schemas
	}
	typeNames := map[string]string{}
	for _, d := range defs {
		typeNames[d.GetName()] = definitionTypeName(d)
	}
	var kept []*unstructured.Unstructured
	for _, s := range schemas {
		name := s.GetName()
		if i := strings.Index(name, "-uischema-"); i >= 0 {
			object := name[i+len("-uischema-"):]
			typeName, ok := typeNames[object]
			if !ok {
				typeName = object
			}
			if plan.skipsDefinition(typeName) {
				continue
			}
		}
		kept = append(kept, s)
	}
	return kept
}

func (p *Plan) skipsDefinition(name string) bool {
	on, listed := p.Definitions[name]
	return listed && !on
}

// recordPlan writes the plan onto the addon's Application.
func recordPlan(app *v1beta1.Application, plan *Plan) error {
	b, err := json.Marshal(plan)
	if err != nil {
		return fmt.Errorf("record the addon plan: %w", err)
	}
	if app.Annotations == nil {
		app.Annotations = map[string]string{}
	}
	app.Annotations[AnnotationAddonPlan] = string(b)
	return nil
}

// markPendingDefinitions labels each definition the cluster does not have,
// or still holds as pending, with the addon Application it waits on. The
// Application controller removes the label once that Application's
// workflow succeeds; until then only that Application may use it.
func markPendingDefinitions(ctx context.Context, cli client.Client, appName string, defs []*unstructured.Unstructured) error {
	for _, d := range defs {
		namespace := d.GetNamespace()
		if namespace == "" {
			namespace = types.DefaultKubeVelaNS
		}
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(d.GroupVersionKind())
		err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: d.GetName()}, current)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return fmt.Errorf("read definition %s: %w", d.GetName(), err)
		case current.GetLabels()[oam.LabelAddonPending] == "":
			continue
		}
		labels := d.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[oam.LabelAddonPending] = appName
		d.SetLabels(labels)
	}
	return nil
}

// applyNewDefinitionsAhead applies, before the addon Application, each
// definition it adds or that is still pending from an earlier attempt, so
// the Application's workflow can use them. They are pending, and are owned
// by the Application when the rest of its outputs are applied after it.
func (h *Installer) applyNewDefinitionsAhead(app *v1beta1.Application, defs []*unstructured.Unstructured) error {
	if err := markPendingDefinitions(h.ctx, h.cli, app.Name, defs); err != nil {
		return err
	}
	for _, d := range defs {
		if d.GetLabels()[oam.LabelAddonPending] == "" || !checkBondComponentExist(*d, *app) {
			continue
		}
		if err := h.apply.Apply(h.ctx, d.DeepCopy(), apply.DisableUpdateAnnotation()); err != nil {
			return fmt.Errorf("apply definition %s ahead of addon application %s: %w", d.GetName(), app.Name, err)
		}
	}
	return nil
}

// ReadPlan reads the plan recorded on an addon Application; nil when it has
// none, as an addon without metadata.cue does.
func ReadPlan(app *v1beta1.Application) (*Plan, error) {
	raw := app.GetAnnotations()[AnnotationAddonPlan]
	if raw == "" {
		return nil, nil
	}
	plan := &Plan{}
	if err := json.Unmarshal([]byte(raw), plan); err != nil {
		return nil, fmt.Errorf("application %s: annotation %s: %w", app.Name, AnnotationAddonPlan, err)
	}
	return plan, nil
}
