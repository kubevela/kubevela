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

package cuetest

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	clusterv1alpha1 "github.com/oam-dev/cluster-gateway/pkg/apis/cluster/v1alpha1"
	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	utilversion "k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
	velacommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

// RenderedAddon is what enabling an addon would install.
type RenderedAddon struct {
	Application map[string]any
	// Components are the Application's components, by name.
	Components map[string]map[string]any
	// Auxiliaries are the objects installed beside the Application.
	Auxiliaries []map[string]any
	// Definitions are keyed by kind, then name.
	Definitions map[string]map[string]map[string]any
	// ConfigTemplates, Schemas and Views are keyed by name.
	ConfigTemplates map[string]map[string]any
	Schemas         map[string]map[string]any
	Views           map[string]map[string]any
	// Plan is the install plan: which scenarios hold, and what they install.
	Plan map[string]any
}

// AddonInput is what an addon renders with: its parameters, which of the
// APIs its metadata.cue declares the cluster serves (any left out is not),
// when given, the facts its requirements are checked against, and the
// installed addon it upgrades.
type AddonInput struct {
	Parameter map[string]any
	APIs      map[string]bool
	Facts     *AddonFacts
	AddonUpgrade
}

// AddonUpgrade is where a render installs the addon and the installed addon
// it upgrades. Namespace is the namespace the addon installs into, empty for
// vela-system; PreviousVersion is the installed version, empty for a fresh
// install; PreviousParameters are the parameters it is installed with, nil
// for a fresh install; Acknowledge names the breaking boundaries the upgrade accepts
// crossing; InUse are the crate definitions Applications use, as
// <crate>/<line>/<name>, pinned @<revision> or not.
type AddonUpgrade struct {
	Namespace          string
	PreviousVersion    string
	PreviousParameters map[string]any
	Acknowledge        []string
	InUse              []string
}

// AddonFacts stand in for the hub an addon's requirements are checked
// against: vela-core's version and feature gates, the cluster's version,
// and the API kinds it serves as Kind.group, beyond those APIs names. The
// gates answer metadata.yaml's system.featureGates and those of every
// system.conditional entry the plan applies.
type AddonFacts struct {
	Vela         string          `json:"vela,omitempty"`
	Kubernetes   string          `json:"kubernetes,omitempty"`
	FeatureGates map[string]bool `json:"featureGates,omitempty"`
	APIs         []string        `json:"apis,omitempty"`
}

// RenderAddon renders the addon in dir with the given parameters; see
// RenderAddonWith.
func RenderAddon(dir string, parameter map[string]any) (*RenderedAddon, error) {
	return RenderAddonWith(dir, AddonInput{Parameter: parameter})
}

// RenderAddonWith renders the addon in dir through the same functions
// `vela addon enable` uses, without installing anything: its godef/ Go
// definitions are compiled in and it is validated, and a Go definition named
// as a CUE one is refused, as without --override-definitions. It is planned
// first, so only what the plan installs is rendered, and its crates become
// components. Requirements are checked, and templates see the hub as
// context.cluster and context.system.featureGates, only when in.Facts is
// given. The hub
// it renders against has registered every cluster parameter.clusters names,
// and, given in.PreviousVersion, has the addon installed at that version:
// the upgrade rules apply to the move, templates see it as
// context.addon.previousVersion, and the crate lines and members in.InUse
// names stay, deprecated, where the plan leaves them out. Given
// in.PreviousParameters, the addon is installed with them, and templates see
// them, and the scenarios they plan, as context.addon.previousParameters and
// previousScenarios when they differ from the parameters rendered.
func RenderAddonWith(dir string, in AddonInput) (*RenderedAddon, error) {
	ctx := context.Background()
	pkg, err := addon.PrepareLocalInstallPackage(ctx, filepath.Base(dir), dir, false)
	if err != nil {
		return nil, err
	}
	if len(in.InUse) > 0 && in.PreviousVersion == "" {
		return nil, fmt.Errorf("inUse needs previousVersion: only an upgrade leaves out what is installed")
	}
	pkg.Namespace = in.Namespace
	parameter := in.Parameter
	if parameter == nil {
		parameter = map[string]any{}
	}
	known, err := declaredAPIs(pkg, in.APIs)
	if err != nil {
		return nil, err
	}
	installed, err := in.installed(ctx, pkg, known)
	if err != nil {
		return nil, err
	}
	// Every declared API is in known, so the mapper is never read.
	if pkg, err = addon.PlanFor(ctx, meta.NewDefaultRESTMapper(nil), pkg, parameter, known); err != nil {
		return nil, err
	}
	cli := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(append(clusterSecrets(parameter), installed...)...).Build()
	compared, _, err := addon.CheckUpgrade(ctx, cli, pkg, parameter, addon.UpgradeInputs{Acknowledged: in.Acknowledge})
	if err != nil {
		return nil, err
	}
	pkg.Plan.UpgradeVersion = compared
	if pkg.PreviousVersion, err = addon.PreviousAddonVersion(ctx, cli, pkg.Name, pkg.Version); err != nil {
		return nil, err
	}
	if err := addon.ReadPreviousParameters(ctx, cli, pkg, parameter); err != nil {
		return nil, err
	}
	if err := addon.KeepCrateLinesUsed(ctx, pkg, addon.ReferencedCrateUsage(in.InUse)); err != nil {
		return nil, err
	}
	hub := in.hub(pkg)
	if in.Facts != nil {
		if pkg.Hub, err = addon.NewHubContext(hub); err != nil {
			return nil, err
		}
		_, facts, _ := hub()
		if err := addon.CheckPlannedRequirements(pkg, pkg.Plan, facts); err != nil {
			return nil, err
		}
	}
	app, auxiliaries, err := addon.RenderApp(ctx, pkg, cli, parameter)
	if err != nil {
		return nil, err
	}
	if app, err = addon.AddCrateComponents(ctx, app, pkg, parameter, hub, nil, Modules, DefKit); err != nil {
		return nil, err
	}
	if pkg.Conditions != nil {
		if err := addon.RecordPlan(app, pkg.Plan); err != nil {
			return nil, err
		}
	}
	out := &RenderedAddon{Components: map[string]map[string]any{}}
	if out.Application, err = toMap(app); err != nil {
		return nil, err
	}
	for _, comp := range app.Spec.Components {
		if out.Components[comp.Name], err = toMap(comp); err != nil {
			return nil, err
		}
	}
	for _, obj := range auxiliaries {
		out.Auxiliaries = append(out.Auxiliaries, obj.Object)
	}
	rendered, err := addon.RenderDefinitions(pkg, nil)
	if err != nil {
		return nil, err
	}
	definitions := addon.ApplyingDefinitions(pkg.Plan, rendered)
	configTemplates, err := addon.RenderConfigTemplates(ctx, pkg, cli)
	if err != nil {
		return nil, err
	}
	schemas, err := addon.RenderDefinitionSchema(pkg)
	if err != nil {
		return nil, err
	}
	schemas = addon.ApplyingSchemas(pkg.Plan, rendered, schemas)
	views, err := addon.RenderViews(ctx, pkg)
	if err != nil {
		return nil, err
	}
	if out.Plan, err = toMap(pkg.Plan); err != nil {
		return nil, err
	}
	if out.Definitions, err = byKindAndName(definitions); err != nil {
		return nil, err
	}
	for _, into := range []struct {
		objs []*unstructured.Unstructured
		to   *map[string]map[string]any
	}{
		{configTemplates, &out.ConfigTemplates},
		{schemas, &out.Schemas},
		{views, &out.Views},
	} {
		if *into.to, err = byName(into.objs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// installed is the addon as installed before the render: its Application,
// at PreviousVersion, else at the version rendered, with the plan its
// PreviousParameters make, and its args Secret holding them. Nothing is
// installed when neither is given.
func (up AddonUpgrade) installed(ctx context.Context, pkg *addon.InstallPackage, known map[string]bool) ([]client.Object, error) {
	if up.PreviousVersion == "" && up.PreviousParameters == nil {
		return nil, nil
	}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name:      addonutil.Addon2AppName(pkg.Name),
		Namespace: types.DefaultKubeVelaNS,
		Labels:    map[string]string{oam.LabelAddonName: pkg.Name, oam.LabelAddonVersion: pkg.Version},
	}}
	if up.PreviousVersion != "" {
		app.Labels[oam.LabelAddonVersion] = up.PreviousVersion
		app.Annotations = map[string]string{oam.AnnotationAddonPreviousVersion: up.PreviousVersion}
	}
	if up.PreviousParameters == nil {
		return []client.Object{app}, nil
	}
	previous, err := addon.PlanFor(ctx, meta.NewDefaultRESTMapper(nil), pkg, up.PreviousParameters, known)
	if err != nil {
		return nil, fmt.Errorf("previousParameters: %w", err)
	}
	if pkg.Conditions != nil {
		if err := addon.RecordPlan(app, previous.Plan); err != nil {
			return nil, err
		}
	}
	return []client.Object{app, addon.RenderArgsSecret(pkg, up.PreviousParameters)}, nil
}

// clusterSecrets register the clusters parameter.clusters names, as
// cluster-gateway reads them, so a legacy addon deploying to runtime
// clusters renders as on a hub that has them.
func clusterSecrets(parameter map[string]any) []client.Object {
	names, _ := parameter[types.ClustersArg].([]any)
	var secrets []client.Object
	for _, n := range names {
		name, _ := n.(string)
		name = strings.TrimSpace(name)
		if name == "" || name == multicluster.ClusterLocalName {
			continue
		}
		secrets = append(secrets, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: multicluster.ClusterGatewaySecretNamespace,
			Labels: map[string]string{
				clustercommon.LabelKeyClusterCredentialType: string(clusterv1alpha1.CredentialTypeX509Certificate),
				clustercommon.LabelKeyClusterEndpointType:   string(clusterv1alpha1.ClusterEndpointTypeConst),
			},
		}})
	}
	return secrets
}

func (r *RenderedAddon) result() map[string]any {
	auxiliaries := make([]any, 0, len(r.Auxiliaries))
	for _, a := range r.Auxiliaries {
		auxiliaries = append(auxiliaries, a)
	}
	return map[string]any{
		"application":     r.Application,
		"components":      objects(r.Components),
		"auxiliaries":     auxiliaries,
		"definitions":     byKind(r.Definitions),
		"configTemplates": objects(r.ConfigTemplates),
		"schemas":         objects(r.Schemas),
		"views":           objects(r.Views),
		"plan":            r.Plan,
	}
}

// byName keys objects of one kind by name.
func byName(objs []*unstructured.Unstructured) (map[string]map[string]any, error) {
	out := make(map[string]map[string]any, len(objs))
	for _, o := range objs {
		if _, clash := out[o.GetName()]; clash {
			return nil, fmt.Errorf("the addon ships two %ss named %q", o.GetKind(), o.GetName())
		}
		out[o.GetName()] = o.Object
	}
	return out, nil
}

// byKindAndName keys definitions by kind, then name: names are unique only
// within a kind.
func byKindAndName(objs []*unstructured.Unstructured) (map[string]map[string]map[string]any, error) {
	kinds := map[string][]*unstructured.Unstructured{}
	for _, o := range objs {
		kinds[o.GetKind()] = append(kinds[o.GetKind()], o)
	}
	out := make(map[string]map[string]map[string]any, len(kinds))
	for kind, of := range kinds {
		named, err := byName(of)
		if err != nil {
			return nil, err
		}
		out[kind] = named
	}
	return out, nil
}

func byKind(m map[string]map[string]map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = objects(v)
	}
	return out
}

func toMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding %T: %w", v, err)
	}
	// util/json keeps whole numbers as int64, as Kubernetes objects hold them.
	var out map[string]any
	if err := utiljson.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("decoding %T: %w", v, err)
	}
	return out, nil
}

// declaredAPIs is a result for every API metadata.cue declares: served if
// apis says so, else not. An API it does not declare is refused.
func declaredAPIs(pkg *addon.InstallPackage, apis map[string]bool) (map[string]bool, error) {
	declared := map[string]addon.APIRef{}
	if pkg.Conditions != nil {
		declared = pkg.Conditions.APIs
	}
	for _, name := range sortedKeys(apis) {
		if _, ok := declared[name]; !ok {
			return nil, fmt.Errorf("apis.%s is not declared in system.apis", name)
		}
	}
	known := make(map[string]bool, len(declared))
	for name := range declared {
		known[name] = apis[name]
	}
	return known, nil
}

// hub stands in for the hub an inline crate's conditions and requirements
// read. Without facts every requirement is met and the cluster's version
// is unknown.
func (in AddonInput) hub(pkg *addon.InstallPackage) addon.HubReader {
	return func() (crate.Cluster, crate.Facts, error) {
		f := in.Facts
		if f == nil {
			return crate.Cluster{}, crate.Facts{
				Gate:   func(string) (bool, bool) { return true, true },
				Serves: func(string, string) (bool, error) { return true, nil },
			}, nil
		}
		cluster := crate.Cluster{VelaVersion: f.Vela, KubernetesVersion: crate.Version{GitVersion: f.Kubernetes}}
		if v, err := utilversion.ParseGeneric(f.Kubernetes); err == nil {
			cluster.KubernetesVersion.Major, cluster.KubernetesVersion.Minor = int(v.Major()), int(v.Minor())
		}
		served := map[string]bool{}
		for _, api := range f.APIs {
			served[api] = true
		}
		if pkg.Conditions != nil {
			for name, ref := range pkg.Conditions.APIs {
				if in.APIs[name] {
					served[ref.Kind+"."+ref.Group] = true
				}
			}
		}
		return cluster, crate.Facts{
			VelaVersion:       f.Vela,
			KubernetesVersion: f.Kubernetes,
			FeatureGates:      f.FeatureGates,
			Gate: func(name string) (bool, bool) {
				on, known := f.FeatureGates[name]
				return on, known
			},
			Serves: func(group, kind string) (bool, error) {
				return served[kind+"."+group], nil
			},
		}, nil
	}
}
