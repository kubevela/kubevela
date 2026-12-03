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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	velacache "github.com/oam-dev/kubevela/pkg/cache"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// DefinitionRef names one definition object.
type DefinitionRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// DeprecatedDefinition is a definition the plan leaves out that stays
// installed, deprecated, with the Applications that use it.
type DeprecatedDefinition struct {
	DefinitionRef `json:",inline"`
	// Type is how Applications write a crate definition,
	// <crate>/<line>/<name>; empty for a definition the addon installs itself.
	Type string `json:"type,omitempty"`
	// By is the addon version that first left it out, once it has.
	By     string                 `json:"by,omitempty"`
	UsedBy []types.NamespacedName `json:"usedBy,omitempty"`
}

// DisplayName is the definition as Applications write it: its Type for a
// crate definition, else its name.
func (d DeprecatedDefinition) DisplayName() string {
	if d.Type != "" {
		return d.Type
	}
	return d.Name
}

// UpgradePlan is what an enable or upgrade does to the definitions the
// addon renders.
type UpgradePlan struct {
	// Install are applying definitions the cluster does not have.
	Install []DefinitionRef `json:"install,omitempty"`
	// Kept are applying definitions the cluster has.
	Kept []DefinitionRef `json:"kept,omitempty"`
	// Restore are applying definitions an earlier upgrade deprecated.
	Restore []DefinitionRef `json:"restore,omitempty"`
	// Prune are definitions the addon installed that the plan now leaves out,
	// or the addon no longer ships, and no Application uses: they are
	// deleted, including one an earlier upgrade deprecated.
	Prune []DefinitionRef `json:"prune,omitempty"`
	// Deprecate are definitions the addon installed that the plan now leaves
	// out, or the addon no longer ships, which Applications use, whether by
	// name, pinned to a revision, or redirected to it: they stay, deprecated,
	// until an upgrade finds them unused.
	Deprecate []DeprecatedDefinition `json:"deprecate,omitempty"`
	// CrateDeprecate are crate definitions the plan leaves out that the
	// crate Application keeps rendering, deprecated, while Applications use
	// them; it collects them once unused.
	CrateDeprecate []DeprecatedDefinition `json:"crateDeprecate,omitempty"`
}

// PlanUpgrade sorts the definitions an addon renders by what the plan does
// with each, then the definitions the addon Application installed that it no
// longer renders. Only a definition the addon Application installed is
// pruned or deprecated. The crate definitions the plan keeps, as
// KeepCrateLinesInUse records them, are listed too.
func PlanUpgrade(ctx context.Context, cli client.Client, appName string, plan *Plan, rendered []*unstructured.Unstructured) (*UpgradePlan, error) {
	up, _, err := planUpgrade(ctx, cli, appName, plan, rendered)
	return up, err
}

// planUpgrade is PlanUpgrade, with the installed object of each definition
// the addon no longer renders.
func planUpgrade(ctx context.Context, cli client.Client, appName string, plan *Plan, rendered []*unstructured.Unstructured) (*UpgradePlan, map[DefinitionRef]*unstructured.Unstructured, error) {
	up := &UpgradePlan{}
	var users map[string][]types.NamespacedName
	readUsers := func() (map[string][]types.NamespacedName, error) {
		if users == nil {
			var err error
			if users, err = definitionUsers(ctx, cli); err != nil {
				return nil, err
			}
		}
		return users, nil
	}
	// A definition left out is kept, deprecated, while an Application uses
	// it, and collected by the first upgrade after none does. For one a
	// rendered definition replaces, only an Application pinned to it uses it:
	// one naming it follows the replacement.
	leaveOut := func(ref DefinitionRef, current *unstructured.Unstructured) error {
		if _, err := readUsers(); err != nil {
			return err
		}
		by := current.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy]
		usedBy := users[ref.Kind+"/"+ref.Name]
		if len(usedBy) == 0 {
			up.Prune = append(up.Prune, ref)
			return nil
		}
		up.Deprecate = append(up.Deprecate, DeprecatedDefinition{DefinitionRef: ref, By: by, UsedBy: usedBy})
		return nil
	}
	for _, d := range rendered {
		ref := DefinitionRef{Kind: d.GetKind(), Name: d.GetName()}
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(d.GroupVersionKind())
		err := cli.Get(ctx, client.ObjectKey{Namespace: definitionNamespace(d), Name: d.GetName()}, current)
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, nil, fmt.Errorf("read definition %s: %w", d.GetName(), err)
		}
		exists := err == nil
		deprecated := exists && current.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy] != ""
		if !plan.skipsDefinition(definitionTypeName(d)) {
			switch {
			case !exists:
				up.Install = append(up.Install, ref)
			case deprecated:
				up.Restore = append(up.Restore, ref)
			default:
				up.Kept = append(up.Kept, ref)
			}
			continue
		}
		if !exists || !installedBy(current, appName) {
			continue
		}
		if err := leaveOut(ref, current); err != nil {
			return nil, nil, err
		}
	}
	dropped, err := droppedDefinitions(ctx, cli, appName, rendered)
	if err != nil {
		return nil, nil, err
	}
	installed := make(map[DefinitionRef]*unstructured.Unstructured, len(dropped))
	for _, d := range dropped {
		ref := DefinitionRef{Kind: d.GetKind(), Name: d.GetName()}
		installed[ref] = d
		if err := leaveOut(ref, d); err != nil {
			return nil, nil, err
		}
	}
	kept, err := keptCrateDefinitions(ctx, cli, plan, readUsers)
	if err != nil {
		return nil, nil, err
	}
	up.CrateDeprecate = kept
	return up, installed, nil
}

// DefinitionsComponent is the component of the addon Application that the
// addon component applies the addon's definitions with, workflow steps
// aside.
const DefinitionsComponent = "addon-definitions"

// droppedDefinitions are the definitions the addon Application installed
// from the addon's definitions that rendered does not include. Crate
// definitions are left to keptCrateDefinitions.
func droppedDefinitions(ctx context.Context, cli client.Client, appName string, rendered []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	shipped := make(map[DefinitionRef]bool, len(rendered))
	for _, d := range rendered {
		shipped[DefinitionRef{Kind: d.GetKind(), Name: d.GetName()}] = true
	}
	var out []*unstructured.Unstructured
	for _, kind := range definitionKinds {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(v1beta1.SchemeGroupVersion.WithKind(kind + "List"))
		err := cli.List(ctx, list, client.InNamespace(velatypes.DefaultKubeVelaNS))
		if meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list %ss: %w", kind, err)
		}
		for i := range list.Items {
			d := &list.Items[i]
			d.SetGroupVersionKind(v1beta1.SchemeGroupVersion.WithKind(kind))
			if shipped[DefinitionRef{Kind: kind, Name: d.GetName()}] || d.GetLabels()[velatypes.LabelDefinitionCrate] != "" ||
				d.GetDeletionTimestamp() != nil || !shippedBy(d, appName) {
				continue
			}
			out = append(out, d)
		}
	}
	return out, nil
}

// deprecatedDefinitionsShippedBy are the definitions the addon Application
// installed from the addon's definitions that it keeps deprecated, which its
// annotations no longer list. Crate definitions are left to their crates.
func deprecatedDefinitionsShippedBy(ctx context.Context, cli client.Client, appName string) ([]DefinitionRef, error) {
	var out []DefinitionRef
	for _, kind := range definitionKinds {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(v1beta1.SchemeGroupVersion.WithKind(kind + "List"))
		err := cli.List(ctx, list, client.InNamespace(velatypes.DefaultKubeVelaNS))
		if meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list %ss: %w", kind, err)
		}
		for i := range list.Items {
			d := &list.Items[i]
			if d.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy] == "" || d.GetLabels()[velatypes.LabelDefinitionCrate] != "" ||
				!shippedBy(d, appName) {
				continue
			}
			out = append(out, DefinitionRef{Kind: kind, Name: d.GetName()})
		}
	}
	return out, nil
}

// shippedBy reports a definition the addon Application installed from the
// addon's definitions: owned by it or pending for it, as the CLI installs
// them, or applied by its definitions components, as the addon component
// does. A definition the addon's resources apply is not one.
func shippedBy(def *unstructured.Unstructured, appName string) bool {
	labels := def.GetLabels()
	if labels[oam.LabelAppName] == appName && labels[oam.LabelAppNamespace] == velatypes.DefaultKubeVelaNS {
		component := labels[oam.LabelAppComponent]
		return component == DefinitionsComponent || component == appfile.CarriedDefinitionsComponent
	}
	return installedBy(def, appName)
}

// applyUpgrade prunes, deprecates and restores definitions as up says.
// by is the addon version doing it, addon:<addon>@<version>; a definition
// already deprecated keeps the version that first deprecated it.
func applyUpgrade(ctx context.Context, cli client.Client, by string, up *UpgradePlan) error {
	for _, ref := range up.Prune {
		if err := cli.Delete(ctx, ref.object()); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("prune %s %s: %w", ref.Kind, ref.Name, err)
		}
	}
	mark := func(ref DefinitionRef, deprecate bool) error {
		obj := ref.object()
		if err := cli.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			return fmt.Errorf("read %s %s: %w", ref.Kind, ref.Name, err)
		}
		before := obj.DeepCopy()
		labels, annotations := obj.GetLabels(), obj.GetAnnotations()
		if deprecate {
			if labels == nil {
				labels = map[string]string{}
			}
			if annotations == nil {
				annotations = map[string]string{}
			}
			labels[oam.LabelDefinitionDeprecated] = "true"
			if annotations[oam.AnnotationDefinitionDeprecatedBy] == "" {
				annotations[oam.AnnotationDefinitionDeprecatedBy] = by
			}
		} else {
			delete(labels, oam.LabelDefinitionDeprecated)
			delete(labels, oam.LabelDefinitionDeprecatedCustom)
			delete(annotations, oam.AnnotationDefinitionDeprecatedBy)
		}
		obj.SetLabels(labels)
		obj.SetAnnotations(annotations)
		if err := cli.Patch(ctx, obj, client.MergeFrom(before)); err != nil {
			return fmt.Errorf("mark %s %s: %w", ref.Kind, ref.Name, err)
		}
		return nil
	}
	for _, d := range up.Deprecate {
		if err := mark(d.DefinitionRef, true); err != nil {
			return err
		}
	}
	for _, ref := range up.Restore {
		if err := mark(ref, false); err != nil {
			return err
		}
	}
	return nil
}

func (r DefinitionRef) object() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(v1beta1.SchemeGroupVersion.WithKind(r.Kind))
	u.SetNamespace(velatypes.DefaultKubeVelaNS)
	u.SetName(r.Name)
	return u
}

func definitionNamespace(d *unstructured.Unstructured) string {
	if d.GetNamespace() != "" {
		return d.GetNamespace()
	}
	return velatypes.DefaultKubeVelaNS
}

// installedBy reports a definition the addon Application installed: owned
// by it, pending for it, or applied by its workflow.
func installedBy(def *unstructured.Unstructured, appName string) bool {
	labels := def.GetLabels()
	if labels[oam.LabelAddonPending] == appName {
		return true
	}
	if labels[oam.LabelAppName] == appName && labels[oam.LabelAppNamespace] == velatypes.DefaultKubeVelaNS {
		return true
	}
	for _, o := range def.GetOwnerReferences() {
		if o.Kind == v1beta1.ApplicationKind && o.Name == appName {
			return true
		}
	}
	return false
}

// definitionReference is one definition type an Application writes, with
// the kind of definition it names.
type definitionReference struct {
	kind    string
	capType velatypes.CapType
	typ     string
}

// definitionReferences are the definition types app writes: its components
// and traits, those its override policies name, its policies, workflow steps
// and sub-steps, and its sources. Built-in policy and step types are left out.
func definitionReferences(app *v1beta1.Application) []definitionReference {
	var out []definitionReference
	use := func(kind string, capType velatypes.CapType, typ string) {
		out = append(out, definitionReference{kind: kind, capType: capType, typ: typ})
	}
	for _, c := range app.Spec.Components {
		use(v1beta1.ComponentDefinitionKind, velatypes.TypeComponentDefinition, c.Type)
		for _, t := range c.Traits {
			use(v1beta1.TraitDefinitionKind, velatypes.TypeTrait, t.Type)
		}
	}
	for _, t := range velacache.OverrideComponentTypes(app) {
		use(v1beta1.ComponentDefinitionKind, velatypes.TypeComponentDefinition, t)
	}
	for _, t := range velacache.OverrideTraitTypes(app) {
		use(v1beta1.TraitDefinitionKind, velatypes.TypeTrait, t)
	}
	for _, p := range app.Spec.Policies {
		if !appfile.IsBuiltinPolicyType(p.Type) {
			use(v1beta1.PolicyDefinitionKind, velatypes.TypePolicy, p.Type)
		}
	}
	if app.Spec.Workflow != nil {
		for _, s := range app.Spec.Workflow.Steps {
			if !step.IsBuiltinWorkflowStepType(s.Type) {
				use(v1beta1.WorkflowStepDefinitionKind, velatypes.TypeWorkflowStep, s.Type)
			}
			for _, sub := range s.SubSteps {
				if !step.IsBuiltinWorkflowStepType(sub.Type) {
					use(v1beta1.WorkflowStepDefinitionKind, velatypes.TypeWorkflowStep, sub.Type)
				}
			}
		}
	}
	for _, s := range app.Spec.Sources {
		use(v1beta1.SourceDefinitionKind, velatypes.TypeSource, s.Type)
	}
	return out
}

// definitionResolver resolves the types Applications write to the names of
// the definitions they name, as admission does, caching each by namespace.
type definitionResolver struct {
	cli      client.Client
	resolved map[string]string
}

func newDefinitionResolver(cli client.Client) *definitionResolver {
	return &definitionResolver{cli: cli, resolved: map[string]string{}}
}

// name is the installed name of the definition ref names in namespace, with
// any pinned revision dropped; empty when the type names no definition. A
// read that fails is an error, never kept, so a definition in use is never
// taken for unused.
func (r *definitionResolver) name(ctx context.Context, namespace string, ref definitionReference) (string, error) {
	key := namespace + "|" + ref.kind + "|" + ref.typ
	if name, ok := r.resolved[key]; ok {
		return name, nil
	}
	if strings.Contains(ref.typ, "@") {
		// A pin is never redirected: it uses the definition it names, which
		// is what keeps a replaced definition installed.
		name := naming.DefinitionNameOf(velacache.BaseTypeName(ref.typ))
		r.resolved[key] = name
		return name, nil
	}
	name, err := appfile.ResolveCrateType(oamutil.SetNamespaceInCtx(ctx, namespace), r.cli, ref.typ, ref.capType)
	switch {
	case appfile.IsTypeReferenceError(err) || apierrors.IsNotFound(err):
		name = ""
	case err != nil:
		return "", fmt.Errorf("resolve the %s type %q in namespace %s: %w", ref.kind, ref.typ, namespace, err)
	}
	r.resolved[key] = name
	return name, nil
}

// definitionUsers maps each definition, as <Kind>/<name>, to the
// Applications whose spec uses it, resolving each type as admission does.
func definitionUsers(ctx context.Context, cli client.Client) (map[string][]types.NamespacedName, error) {
	apps := &v1beta1.ApplicationList{}
	if err := cli.List(ctx, apps); err != nil {
		return nil, fmt.Errorf("list applications: %w", err)
	}
	users := map[string][]types.NamespacedName{}
	resolver := newDefinitionResolver(cli)
	for i := range apps.Items {
		app := &apps.Items[i]
		seen := map[string]bool{}
		for _, ref := range definitionReferences(app) {
			name, err := resolver.name(ctx, app.Namespace, ref)
			if err != nil {
				return nil, err
			}
			key := ref.kind + "/" + name
			if name == "" || seen[key] {
				continue
			}
			seen[key] = true
			users[key] = append(users[key], types.NamespacedName{Namespace: app.Namespace, Name: app.Name})
		}
	}
	for k := range users {
		sort.Slice(users[k], func(i, j int) bool { return users[k][i].String() < users[k][j].String() })
	}
	return users, nil
}

// DeprecatedDefinitionsOf lists the definitions an addon Application
// installed that an upgrade deprecated, then those its crate Applications
// keep deprecated, with the Applications using each.
func DeprecatedDefinitionsOf(ctx context.Context, cli client.Client, appName string) ([]DeprecatedDefinition, error) {
	var out []DeprecatedDefinition
	var users map[string][]types.NamespacedName
	readUsers := func() (map[string][]types.NamespacedName, error) {
		if users == nil {
			var err error
			if users, err = definitionUsers(ctx, cli); err != nil {
				return nil, err
			}
		}
		return users, nil
	}
	for _, kind := range definitionKinds {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(v1beta1.SchemeGroupVersion.WithKind(kind + "List"))
		if err := cli.List(ctx, list, client.InNamespace(velatypes.DefaultKubeVelaNS)); err != nil {
			return nil, fmt.Errorf("list %ss: %w", kind, err)
		}
		for i := range list.Items {
			d := &list.Items[i]
			by := d.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy]
			if by == "" || !installedBy(d, appName) {
				continue
			}
			used, err := readUsers()
			if err != nil {
				return nil, err
			}
			out = append(out, DeprecatedDefinition{
				DefinitionRef: DefinitionRef{Kind: kind, Name: d.GetName()}, By: by, UsedBy: used[kind+"/"+d.GetName()],
			})
		}
	}
	crates, err := InstalledCrateComponents(ctx, cli, appName)
	if err != nil {
		return nil, err
	}
	for _, crateName := range sortedKeys(crates) {
		defs, err := crateDefinitions(ctx, cli, client.MatchingLabels{velatypes.LabelDefinitionCrate: crateName})
		if err != nil {
			return nil, err
		}
		for i := range defs {
			d := &defs[i]
			by := d.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy]
			if by == "" {
				continue
			}
			used, err := readUsers()
			if err != nil {
				return nil, err
			}
			out = append(out, DeprecatedDefinition{DefinitionRef: DefinitionRef{Kind: d.GetKind(), Name: d.GetName()},
				Type: crateTypeOf(d), By: by, UsedBy: used[d.GetKind()+"/"+d.GetName()]})
		}
	}
	return out, nil
}

// DeprecatedInUse returns, marked deprecated, each definition the addon
// Application installed that an Application still uses and the plan leaves
// out or the addon no longer renders. It is for an install whose own
// workflow applies the addon's definitions, as the addon component's does:
// rendering it keeps it, and one left out is collected. A definition the
// addon no longer renders is taken from the cluster. by is
// addon:<addon>@<version>, used where no earlier version deprecated it.
func DeprecatedInUse(ctx context.Context, cli client.Client, appName, by string, plan *Plan, rendered []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	up, installed, err := planUpgrade(ctx, cli, appName, plan, rendered)
	if err != nil {
		return nil, err
	}
	var out []*unstructured.Unstructured
	for _, d := range up.Deprecate {
		if len(d.UsedBy) == 0 {
			continue
		}
		kept := renderedDefinition(rendered, d.DefinitionRef)
		if current, ok := installed[d.DefinitionRef]; ok {
			kept = desiredFromInstalled(current)
		}
		if kept == nil {
			continue
		}
		labels, annotations := kept.GetLabels(), kept.GetAnnotations()
		if labels == nil {
			labels = map[string]string{}
		}
		if annotations == nil {
			annotations = map[string]string{}
		}
		labels[oam.LabelDefinitionDeprecated] = "true"
		annotations[oam.AnnotationDefinitionDeprecatedBy] = by
		if d.By != "" {
			annotations[oam.AnnotationDefinitionDeprecatedBy] = d.By
		}
		kept.SetLabels(labels)
		kept.SetAnnotations(annotations)
		out = append(out, kept)
	}
	return out, nil
}

// InstalledSchemas are the UI schema ConfigMaps the addon Application
// applied for defs, as objects to apply. A schema is named
// <type>-uischema-<definition name>.
func InstalledSchemas(ctx context.Context, cli client.Client, appName string, defs []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	if len(defs) == 0 {
		return nil, nil
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("ConfigMapList"))
	if err := cli.List(ctx, list, client.InNamespace(velatypes.DefaultKubeVelaNS),
		client.MatchingLabels{oam.LabelAppName: appName, oam.LabelAppNamespace: velatypes.DefaultKubeVelaNS}); err != nil {
		return nil, fmt.Errorf("list UI schemas: %w", err)
	}
	var out []*unstructured.Unstructured
	for _, d := range defs {
		for i := range list.Items {
			cm := &list.Items[i]
			if strings.HasSuffix(cm.GetName(), "-uischema-"+d.GetName()) {
				cm.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("ConfigMap"))
				out = append(out, desiredFromInstalled(cm))
			}
		}
	}
	return out, nil
}

// renderedDefinition is a copy of the definition ref names in rendered; nil
// when rendered has none.
func renderedDefinition(rendered []*unstructured.Unstructured, ref DefinitionRef) *unstructured.Unstructured {
	for _, r := range rendered {
		if r.GetKind() == ref.Kind && r.GetName() == ref.Name {
			return r.DeepCopy()
		}
	}
	return nil
}

// desiredFromInstalled is an installed definition as an object to apply:
// without the fields the API server sets, or the record of the last apply.
func desiredFromInstalled(installed *unstructured.Unstructured) *unstructured.Unstructured {
	d := installed.DeepCopy()
	for _, f := range []string{"resourceVersion", "uid", "managedFields", "creationTimestamp", "generation", "selfLink"} {
		unstructured.RemoveNestedField(d.Object, "metadata", f)
	}
	delete(d.Object, "status")
	annotations := d.GetAnnotations()
	delete(annotations, oam.AnnotationLastAppliedConfig)
	delete(annotations, oam.AnnotationLastAppliedTime)
	if len(annotations) == 0 {
		annotations = nil
	}
	d.SetAnnotations(annotations)
	return d
}
