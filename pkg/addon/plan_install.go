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
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

// AnnotationAddonPlan records, on the addon's Application, the plan it was
// last enabled or upgraded with.
const AnnotationAddonPlan = oam.AnnotationAddonPlan

// PlanFor plans pkg against the cluster mapper reads, and returns a planned
// copy: Plan set and Dependencies replaced by the plan's. pkg itself is left
// alone, since the registry cache may share it. known holds system.apis
// results found earlier in the same install, and gains the new ones.
func PlanFor(ctx context.Context, mapper meta.RESTMapper, pkg *InstallPackage, args map[string]any, known map[string]bool) (*InstallPackage, error) {
	var apis map[string]bool
	if pkg.Conditions != nil && len(pkg.Conditions.APIs) > 0 {
		if mapper == nil {
			return nil, fmt.Errorf("addon %s: system.apis cannot be looked up without a cluster", pkg.Name)
		}
		if known == nil {
			known = map[string]bool{}
		}
		var err error
		if apis, err = discoverAPIs(mapper, pkg.Conditions.APIs, known); err != nil {
			return nil, fmt.Errorf("addon %s: %w", pkg.Name, err)
		}
	}
	plan, err := PlanAddon(ctx, pkg, args, apis)
	if err != nil {
		return nil, err
	}
	planned := *pkg
	planned.Plan = plan
	planned.Dependencies = plannedDependencies(plan)
	return &planned, nil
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
	return CheckConditionalRequirements(h.ctx, h.cli, h.dc, addon, plan)
}

// CheckConditionalRequirements checks each requirement metadata.cue makes
// that the plan applies; metadata.yaml's floor is checked on its own.
func CheckConditionalRequirements(ctx context.Context, cli client.Client, dc *discovery.DiscoveryClient, addon *InstallPackage, plan *Plan) error {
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
			if err := checkAddonVersionMeetRequired(ctx, req, cli, dc); err != nil {
				return fmt.Errorf("addon %s requires %s for %s: %w", addon.Name, versionsOf(r), why, err)
			}
		}
		if err := checkFeatureGates(ctx, cli, r.FeatureGates); err != nil {
			return fmt.Errorf("addon %s requires feature gates %s for %s: %w", addon.Name, strings.Join(r.FeatureGates, ", "), why, err)
		}
	}
	return nil
}

// versionsOf names a requirement's version ranges as written.
func versionsOf(r PlannedRequirement) string {
	var parts []string
	if r.Vela != "" {
		parts = append(parts, "vela "+r.Vela)
	}
	if r.Kubernetes != "" {
		parts = append(parts, "kubernetes "+r.Kubernetes)
	}
	return strings.Join(parts, ", ")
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

// ApplyingDefinitions drops the definitions the plan leaves out.
func ApplyingDefinitions(plan *Plan, defs []*unstructured.Unstructured) []*unstructured.Unstructured {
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

// ApplyingSchemas drops the UI schemas of the definitions the plan leaves
// out. A schema is named <type>-uischema-<object name>; defs are the
// rendered definitions, which map an object name to the name the plan uses.
func ApplyingSchemas(plan *Plan, defs, schemas []*unstructured.Unstructured) []*unstructured.Unstructured {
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

// RecordPlan writes the plan onto the addon's Application.
func RecordPlan(app *v1beta1.Application, plan *Plan) error {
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

// appliedAhead reports whether applyNewDefinitionsAhead applies d: a
// workflow step definition the addon adds or still holds as pending, which
// the addon Application's own workflow may use. Any other definition may
// name a kind the addon's resources serve, so it waits for the Application.
func appliedAhead(d *unstructured.Unstructured) bool {
	return d.GetLabels()[oam.LabelAddonPending] != "" && d.GetKind() == "WorkflowStepDefinition"
}

// applyNewDefinitionsAhead applies, before the addon Application, each
// definition appliedAhead selects. They are pending, and are owned by the
// Application when the rest of its outputs are applied after it.
func (h *Installer) applyNewDefinitionsAhead(app *v1beta1.Application, defs []*unstructured.Unstructured) error {
	if err := markPendingDefinitions(h.ctx, h.cli, app.Name, defs); err != nil {
		return err
	}
	for _, d := range defs {
		if !appliedAhead(d) || !checkBondComponentExist(*d, *app) {
			continue
		}
		if err := h.apply.Apply(h.ctx, d.DeepCopy(), apply.DisableUpdateAnnotation()); err != nil {
			return fmt.Errorf("apply definition %s ahead of addon application %s: %w", d.GetName(), app.Name, err)
		}
	}
	return nil
}

// removeUnownedPending deletes the definitions pending for the addon
// Application appName that nothing owns, ones applied ahead of an
// Application that was never created, and returns how many it deleted.
func removeUnownedPending(ctx context.Context, cli client.Client, appName string) (int, error) {
	var removed int
	for _, kind := range []string{"ComponentDefinition", "TraitDefinition", "PolicyDefinition", "WorkflowStepDefinition", "SourceDefinition"} {
		list := &unstructured.UnstructuredList{}
		list.SetAPIVersion(v1beta1.SchemeGroupVersion.String())
		list.SetKind(kind + "List")
		if err := cli.List(ctx, list, client.MatchingLabels{oam.LabelAddonPending: appName}); err != nil {
			return removed, fmt.Errorf("list %ss pending for %s: %w", kind, appName, err)
		}
		for i := range list.Items {
			d := &list.Items[i]
			if len(d.GetOwnerReferences()) > 0 {
				continue
			}
			if err := cli.Delete(ctx, d); client.IgnoreNotFound(err) != nil {
				return removed, fmt.Errorf("delete %s %s: %w", kind, d.GetName(), err)
			}
			removed++
		}
	}
	return removed, nil
}

// ownDefinitionAppliedAhead makes app the owner of a definition
// applyNewDefinitionsAhead applied. It patches only the owner references,
// so the Application controller may already have released it.
func ownDefinitionAppliedAhead(ctx context.Context, cli client.Client, d *unstructured.Unstructured, app *v1beta1.Application) error {
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(d.GroupVersionKind())
	namespace := d.GetNamespace()
	if namespace == "" {
		namespace = types.DefaultKubeVelaNS
	}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: d.GetName()}, current); err != nil {
		return fmt.Errorf("read definition %s to own it: %w", d.GetName(), err)
	}
	for _, ref := range current.GetOwnerReferences() {
		if ref.Kind == v1beta1.ApplicationKind && ref.Name == app.Name && ref.UID == app.UID {
			return nil
		}
	}
	owned := current.DeepCopy()
	addOwner(owned, app)
	if err := cli.Patch(ctx, owned, client.MergeFrom(current)); err != nil {
		return fmt.Errorf("own definition %s: %w", d.GetName(), err)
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

// CheckDependenciesInstalled refuses an addon whose applying dependency is
// not enabled, for an install that cannot install it, as the addon
// component's cannot.
func CheckDependenciesInstalled(ctx context.Context, cli client.Client, pkg *InstallPackage) error {
	for _, d := range pkg.Dependencies {
		status, err := GetAddonStatus(ctx, cli, d.Name)
		if err != nil {
			return fmt.Errorf("addon %s: check dependency %s: %w", pkg.Name, d.Name, err)
		}
		why := ""
		if pkg.Plan != nil && pkg.Conditions != nil {
			for _, pd := range pkg.Plan.Dependencies {
				if pd.Name == d.Name && len(pd.Scenarios) > 0 {
					why = " for " + scenarioLabels(pkg, pd.Scenarios)
				}
			}
		}
		if status.AddonPhase != "enabled" {
			return fmt.Errorf("addon %s needs addon %s%s, which is not enabled; enable it first, or install it with an addon component this one dependsOn", pkg.Name, d.Name, why)
		}
		if d.Version != "" {
			ok, err := checkSemVer(status.InstalledVersion, d.Version)
			if err != nil {
				return fmt.Errorf("addon %s: dependency %s: %w", pkg.Name, d.Name, err)
			}
			if !ok {
				return fmt.Errorf("addon %s needs addon %s %s%s; %s is enabled", pkg.Name, d.Name, d.Version, why, status.InstalledVersion)
			}
		}
	}
	return nil
}
