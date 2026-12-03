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

package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/kubevela/pkg/util/singleton"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/policy/placement"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// rendererImpl fetches a crate and renders its owned Application.
type rendererImpl struct {
	// fetchFn is a seam for tests. Production leaves it nil and the real
	// FetchCrate is built per call, so no Kubernetes client is required at
	// construction time (init runs before the singletons are populated).
	fetchFn func(ctx context.Context, registry, crateName, version string) (*crate.Crate, error)
	// clusterFn is a seam for tests; production reads the hub's version.
	clusterFn func() (crate.Cluster, error)
	// factsFn is a seam for tests; production reads vela-core's own gates
	// and the hub's kinds.
	factsFn func(crate.Cluster) crate.Facts
	// fetchModuleFn is a seam for tests. Production fetches a line's module
	// through the registry store, as fetch does a crate.
	fetchModuleFn func(ctx context.Context, registry, name, version string) (*crate.Module, error)
	// installedFn reads what the hub holds of a crate, so a render keeps the
	// definitions Applications use; nil keeps nothing past the crate's own
	// decision.
	installedFn crate.InstalledReader
}

// NewRenderer builds the crate render service. It reads the Kubernetes client
// from the kubevela-pkg singleton at call time, not at construction, so callers
// may register it before the client is configured.
func NewRenderer() api.Renderer { return &rendererImpl{} }

// Register installs the render-only crate service as the process-wide renderer
// used by the vela/crate CueX provider. installed reads what the hub holds of
// a crate, so each render keeps the definitions Applications use.
func Register(installed crate.InstalledReader) {
	api.SetDefaultRenderer(&rendererImpl{installedFn: installed})
}

// fetch resolves the crate through the injected seam (tests) or the real
// registry-backed FetchCrate (production).
func (r *rendererImpl) fetch(ctx context.Context, registry, crateName, version string) (*crate.Crate, error) {
	if r.fetchFn != nil {
		return r.fetchFn(ctx, registry, crateName, version)
	}
	return NewService(crate.NewStore(singleton.KubeClient.Get())).FetchCrate(ctx, registry, crateName, version)
}

// modules fetches the module a line names, from the registry the source names
// or else from defaultRegistry, the one the crate came from.
func (r *rendererImpl) modules(defaultRegistry string) crate.ModuleFetcher {
	fetch := r.fetchModuleFn
	if fetch == nil {
		fetch = func(ctx context.Context, registry, name, version string) (*crate.Module, error) {
			return NewService(crate.NewStore(singleton.KubeClient.Get())).FetchModule(ctx, registry, name, version)
		}
	}
	return sourceFetcher(defaultRegistry, fetch)
}

// ModuleFetcher fetches the module a crate line names through the registries
// in store, from the registry the source names or else from defaultRegistry.
func ModuleFetcher(store component.RegistryDataStore, defaultRegistry string) crate.ModuleFetcher {
	return sourceFetcher(defaultRegistry, NewService(store).FetchModule)
}

func sourceFetcher(defaultRegistry string, fetch func(ctx context.Context, registry, name, version string) (*crate.Module, error)) crate.ModuleFetcher {
	return func(ctx context.Context, src crate.Source) (*crate.Module, error) {
		registry := src.Registry
		if registry == "" {
			registry = defaultRegistry
		}
		return fetch(ctx, registry, src.Name, src.Version)
	}
}

// RenderCrate fetches the named crate and the modules its lines name, and
// renders its owned Application. vela-core builds no Go: a DefKit crate
// installs the definitions the vela CLI compiled into it.
func (r *rendererImpl) RenderCrate(ctx context.Context, req api.CrateRequest) (*api.CrateResult, error) {
	parsed, err := r.fetch(ctx, req.Registry, req.Crate, req.Version)
	if err != nil {
		return nil, err
	}
	if parsed, err = crate.ResolveDefKit(ctx, parsed, nil); err != nil {
		return nil, err
	}
	if parsed, err = crate.ResolveSources(ctx, parsed, r.modules(req.Registry)); err != nil {
		return nil, err
	}
	if req.SkipAuxiliary {
		parsed = crate.WithoutAuxiliary(parsed)
	}
	cluster, err := r.cluster()
	if err != nil {
		return nil, err
	}
	var held []crate.Installed
	if r.installedFn != nil {
		if held, err = r.installedFn(ctx, parsed.Name); err != nil {
			return nil, err
		}
	}
	app, err := RenderInstall(ctx, parsed, held, crate.Install{
		Parameters: req.Parameters,
		Lines:      req.Lines,
		Deprecated: req.Deprecated,
		Namespace:  req.Namespace,
		Cluster:    cluster,
	}, req.Placement, func() crate.Facts { return r.facts(cluster) })
	if err != nil {
		return nil, err
	}
	return &api.CrateResult{Application: app}, nil
}

// RenderInstall decides parsed for the installer's inputs, checks the
// requirements of the crate and of each line it installs against facts,
// read only when it declares any, keeps what Applications use of held, the
// crate's installed definitions, as crate.KeepInstalled does, and renders its
// owned Application.
func RenderInstall(ctx context.Context, parsed *crate.Crate, held []crate.Installed, in crate.Install, place *v1alpha1.Placement, facts func() crate.Facts) (map[string]interface{}, error) {
	decided, err := crate.Decide(ctx, parsed, in, velacuex.ConditionCompiler.Get())
	if err != nil {
		return nil, err
	}
	if decided.HasRequirements() {
		if err := crate.CheckRequirements(decided, facts()); err != nil {
			return nil, err
		}
	}
	if len(held) > 0 {
		decided = crate.KeepInstalled(decided, held, oam.DeprecatedByCrate(decided.Name, decided.Version))
	}
	return RenderApplication(decided, in.Namespace, place)
}

// cluster returns the injected cluster (tests) or reads the hub's.
func (r *rendererImpl) cluster() (crate.Cluster, error) {
	if r.clusterFn != nil {
		return r.clusterFn()
	}
	return ClusterInfo(singleton.KubeConfig.Get())
}

// facts returns the injected facts (tests) or the hub's.
func (r *rendererImpl) facts(cluster crate.Cluster) crate.Facts {
	if r.factsFn != nil {
		return r.factsFn(cluster)
	}
	return HubFacts(cluster)
}

// RenderApplication builds the crate's owned Application. It is pure: given a
// parsed Crate it touches no cluster and no registry, which is what lets the
// whole tier layout be unit-tested against a fixture.
//
// definitionNamespace is where the crate's definitions install. The owned
// Application itself always lives in the system namespace: it is control-plane
// bookkeeping, so it stays with the control plane even when the capabilities it
// installs belong to a tenant namespace.
//
// Its name stays crate-{crate} with no namespace in it, because a crate
// installs once cluster-wide. A second install into a different namespace is
// meant to fail, and it does: the owned Application is already controlled by
// the first install's deploy Application, so MustBeControlledByApp rejects the
// second (pkg/utils/apply/apply.go).
//
// place is the installer's placement request. Nil means they did not ask,
// and runtime objects then go to every cluster, the hub included
// (placement.AllClusters). An installed auxiliary object that is runtime, an
// explicit placement marker on a crate-level object or an enabled line, a
// runtime default on the crate or an enabled line, or a non-nil place,
// partitions each auxiliary tier by class and adds the topology policies and
// deploy steps that put each class where it belongs. An object with no marker
// and no default is runtime. A disabled line is checked for a bad marker and
// then ignored, because it installs nothing. Otherwise, with every installed
// auxiliary object hub or none at all, the Application is the flat shape,
// which installs on the local cluster.
func RenderApplication(parsed *crate.Crate, definitionNamespace string, place *v1alpha1.Placement) (map[string]interface{}, error) {
	if parsed == nil || parsed.Name == "" {
		return nil, fmt.Errorf("render crate: crate has no name")
	}
	if parsed.NeedsDecide() {
		return nil, fmt.Errorf("render crate %s: it has enabled conditions; run crate.Decide before rendering it", parsed.Name)
	}
	if errs := validation.IsDNS1123Label(parsed.Name); len(errs) > 0 {
		return nil, fmt.Errorf("render crate: invalid crate name %q: %s", parsed.Name, strings.Join(errs, "; "))
	}
	if definitionNamespace == "" {
		definitionNamespace = types.DefaultKubeVelaNS
	}

	var records crateRecords
	var err error
	if records.lines, err = linesRecord(parsed); err != nil {
		return nil, err
	}
	if records.sources, err = sourcesRecord(parsed); err != nil {
		return nil, err
	}
	if records.origin, err = originRecord(parsed); err != nil {
		return nil, err
	}
	triggered, err := partitionTriggered(parsed, place)
	if err != nil {
		return nil, err
	}
	if triggered {
		return renderPartitioned(parsed, definitionNamespace, place, records)
	}

	comps := []interface{}{}

	// The crate-level auxiliary tier is crate-wide and precedes every line
	// beneath it. Its objects install in source order whatever their kind, and
	// the next tier waits until kstatus reads them ready (auxTier).
	crateDep := ""
	if len(parsed.Auxiliary) > 0 {
		crateDep = parsed.Name + "-aux"
		comps = append(comps, auxTier(crateDep, toObjects(parsed.Auxiliary, definitionNamespace), "", parsed.KStatus))
	}

	for _, apiVersion := range enabledLines(parsed) {
		line := parsed.Lines[apiVersion]

		// Each line hangs off the crate-level auxiliary, not off the previous
		// line: lines are siblings, so v2 must not wait on v1.
		dep := crateDep
		if len(line.Auxiliary) > 0 {
			tier := fmt.Sprintf("%s-%s-aux", parsed.Name, apiVersion)
			comps = append(comps, auxTier(tier, toObjects(line.Auxiliary, definitionNamespace), dep, line.KStatus))
			dep = tier
		}

		if len(line.Definitions) == 0 {
			continue
		}
		defs := make([]interface{}, 0, len(line.Definitions))
		for _, def := range line.Definitions {
			stamped, err := stampIdentity(def, parsed.Name, apiVersion, definitionNamespace)
			if err != nil {
				return nil, fmt.Errorf("render crate: %w", err)
			}
			defs = append(defs, stamped)
		}
		comps = append(comps, objectsTier(fmt.Sprintf("%s-%s-defs", parsed.Name, apiVersion), defs, dep))
	}

	return ownedApplication(parsed, records, map[string]interface{}{
		"components": comps,
		"policies":   []interface{}{crateStateKeepPolicy()},
	})
}

// ownedApplication is the crate's owned Application around spec. Its
// publishVersion is crate-<name>-<version>-<hash8 of spec>: its own, so it
// never takes the installing Application's, and new exactly when the spec
// changes.
func ownedApplication(parsed *crate.Crate, records crateRecords, spec map[string]interface{}) (map[string]interface{}, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("render crate %s: hash its spec: %w", parsed.Name, err)
	}
	sum := sha256.Sum256(raw)
	// parsed.Version is parsed from the fetched crate's own _crate.cue, so it
	// is always the concrete tag that was fetched, also for a "latest" request.
	annotations := crateAnnotations(parsed.Version, records)
	annotations[oam.AnnotationPublishVersion] = fmt.Sprintf("crate-%s-%s-%s", parsed.Name, parsed.Version, hex.EncodeToString(sum[:])[:8])
	return map[string]interface{}{
		"apiVersion": "core.oam.dev/v1beta1",
		"kind":       "Application",
		"metadata": map[string]interface{}{
			"name":      "crate-" + parsed.Name,
			"namespace": types.DefaultKubeVelaNS,
			"labels": map[string]interface{}{
				types.LabelDefinitionCrate: parsed.Name,
			},
			"annotations": annotations,
		},
		"spec": spec,
	}, nil
}

// linesRecord is the AnnoCrateLines value: every line and whether
// it installs. json.Marshal sorts the keys, so the value is stable.
func linesRecord(parsed *crate.Crate) (string, error) {
	lines := make(map[string]bool, len(parsed.Lines))
	for v, l := range parsed.Lines {
		lines[v] = l.Enabled
	}
	b, err := json.Marshal(lines)
	if err != nil {
		return "", fmt.Errorf("render crate %s: record its lines: %w", parsed.Name, err)
	}
	return string(b), nil
}

// sourcesRecord is the AnnoCrateLineSources value: the module each
// installing line names, with the revision it was read at. It is empty when
// no installing line names one.
func sourcesRecord(parsed *crate.Crate) (string, error) {
	sources := map[string]crate.Source{}
	for _, v := range enabledLines(parsed) {
		if src := parsed.Lines[v].Source; src != nil {
			sources[v] = *src
		}
	}
	if len(sources) == 0 {
		return "", nil
	}
	b, err := json.Marshal(sources)
	if err != nil {
		return "", fmt.Errorf("render crate %s: record its sources: %w", parsed.Name, err)
	}
	return string(b), nil
}

// originRecord is the AnnoCrateOrigin value: where the crate was
// read. It is empty for a crate parsed from files.
func originRecord(parsed *crate.Crate) (string, error) {
	if parsed.Origin == nil {
		return "", nil
	}
	b, err := json.Marshal(parsed.Origin)
	if err != nil {
		return "", fmt.Errorf("render crate %s: record where it was read: %w", parsed.Name, err)
	}
	return string(b), nil
}

// crateAnnotations are the owned Application's records of what it installs.
func crateAnnotations(version string, records crateRecords) map[string]interface{} {
	annos := map[string]interface{}{
		types.AnnoCrateVersion: version,
		types.AnnoCrateLines:   records.lines,
	}
	if records.sources != "" {
		annos[types.AnnoCrateLineSources] = records.sources
	}
	if records.origin != "" {
		annos[types.AnnoCrateOrigin] = records.origin
	}
	return annos
}

// crateRecords are the JSON records an owned Application carries.
type crateRecords struct {
	lines, sources, origin string
}

// crateTopologies are the topology policies of a partitioned Application.
// The placement package itself does not know they are for a crate.
var crateTopologies = placement.Topologies{Hub: "crate-hub", Runtime: "crate-runtime"}

// crateStage is the deploy step for one tier: deploy-crate-<scope>-<phase>,
// with its override policy crate-<scope>-<phase>-override. The crate's own
// tiers have no scope.
func crateStage(scope, phase, class, tier string, after []string) placement.Stage {
	name := phase
	if scope != "" {
		name = scope + "-" + phase
	}
	st := placement.Stage{
		Step:     "deploy-crate-" + name,
		Override: "crate-" + name + "-override",
		Class:    class,
		After:    after,
	}
	if tier != "" {
		st.Components = []string{tier}
	}
	return st
}

// partitionTriggered reports whether this render leaves the flat shape.
// An installed object that is runtime triggers it, and so do an explicit
// annotation on an installed object, a crate or enabled-line default of
// runtime, and a placement request. An object with no annotation and no
// default is runtime, so only a crate whose installed auxiliary objects are
// all hub, or that has none, stays flat: the flat Application installs on the
// local cluster. A disabled line is not installed, so its objects do not
// change the shape. An invalid placement marker is an error even on a
// disabled line, so a bad value cannot render as if it were unmarked.
func partitionTriggered(parsed *crate.Crate, place *v1alpha1.Placement) (bool, error) {
	found := false
	if parsed.Placement != "" {
		class, err := placement.Normalize(parsed.Placement)
		if err != nil {
			return false, fmt.Errorf("render crate: %w", err)
		}
		if class == oam.PlacementRuntime {
			found = true
		}
	}
	triggers, err := anyTriggers(parsed.Auxiliary, parsed.Placement)
	if err != nil {
		return false, err
	}
	if triggers {
		found = true
	}
	for _, line := range parsed.Lines {
		if line.Placement != "" {
			class, err := placement.Normalize(line.Placement)
			if err != nil {
				return false, fmt.Errorf("render crate: line %s: %w", line.APIVersion, err)
			}
			if line.Enabled && class == oam.PlacementRuntime {
				found = true
			}
		}
		triggers, err := anyTriggers(line.Auxiliary, line.Placement, parsed.Placement)
		if err != nil {
			return false, err
		}
		if line.Enabled && triggers {
			found = true
		}
	}
	return place != nil || found, nil
}

// anyTriggers reports whether any of objs carries a placement annotation or
// is runtime under the inherited defaults, given in precedence order.
func anyTriggers(objs []map[string]interface{}, inherited ...string) (bool, error) {
	found := false
	for _, obj := range objs {
		marked, err := placement.Marked(obj)
		if err != nil {
			return false, fmt.Errorf("render crate: %w", err)
		}
		class, err := placement.Class(obj, inherited...)
		if err != nil {
			return false, fmt.Errorf("render crate: %w", err)
		}
		if marked || class == oam.PlacementRuntime {
			found = true
		}
	}
	return found, nil
}

// renderPartitioned splits every auxiliary tier into the classes it actually
// contains and gives each tier its own deploy step. Definitions are always
// hub, under the same tier name a flat render would have used. The steps run
// as a DAG: the crate's hub tier first, then its runtime tier; a line's hub
// tier after the crate's hub tier; a line's runtime tier after the crate's
// tiers and its own hub tier; a line's definitions last, after all of those.
// One line never waits for another. A deploy step finishes only when its tier
// is healthy on every cluster it targets, so definitions wait for their
// runtime objects on every cluster.
func renderPartitioned(parsed *crate.Crate, namespace string, place *v1alpha1.Placement, records crateRecords) (map[string]interface{}, error) {
	comps := []interface{}{}

	crateRuntime, crateHub := "", ""
	if len(parsed.Auxiliary) > 0 {
		groups, err := placement.SplitAux(parsed.Name+"-aux", parsed.Auxiliary, parsed.Placement)
		if err != nil {
			return nil, fmt.Errorf("render crate: %w", err)
		}
		for _, g := range groups {
			comps = append(comps, auxTier(g.Name, toObjects(g.Objects, namespace), "", parsed.KStatus))
			if g.Class == oam.PlacementHub {
				crateHub = g.Name
			} else {
				crateRuntime = g.Name
			}
		}
	}
	hubStage := crateStage("", "hub", oam.PlacementHub, crateHub, nil)
	runtimeStage := crateStage("", "runtime", oam.PlacementRuntime, crateRuntime, []string{hubStage.Step})
	stages := []placement.Stage{hubStage, runtimeStage}

	for _, apiVersion := range enabledLines(parsed) {
		line := parsed.Lines[apiVersion]
		lineRuntime, lineHub := "", ""
		if len(line.Auxiliary) > 0 {
			groups, err := placement.SplitAux(fmt.Sprintf("%s-%s-aux", parsed.Name, apiVersion), line.Auxiliary, line.Placement, parsed.Placement)
			if err != nil {
				return nil, fmt.Errorf("render crate: %w", err)
			}
			for _, g := range groups {
				comps = append(comps, auxTier(g.Name, toObjects(g.Objects, namespace), "", line.KStatus))
				if g.Class == oam.PlacementHub {
					lineHub = g.Name
				} else {
					lineRuntime = g.Name
				}
			}
		}
		defName := ""
		if len(line.Definitions) > 0 {
			defs := make([]interface{}, 0, len(line.Definitions))
			for _, def := range line.Definitions {
				stamped, err := stampIdentity(def, parsed.Name, apiVersion, namespace)
				if err != nil {
					return nil, fmt.Errorf("render crate: %w", err)
				}
				defs = append(defs, stamped)
			}
			defName = fmt.Sprintf("%s-%s-defs", parsed.Name, apiVersion)
			comps = append(comps, objectsTier(defName, defs, ""))
		}
		lineHubStage := crateStage(apiVersion, "hub", oam.PlacementHub, lineHub, []string{hubStage.Step})
		lineRuntimeStage := crateStage(apiVersion, "runtime", oam.PlacementRuntime, lineRuntime,
			[]string{hubStage.Step, runtimeStage.Step, lineHubStage.Step})
		defsStage := crateStage(apiVersion, "definitions", oam.PlacementHub, defName,
			[]string{hubStage.Step, runtimeStage.Step, lineHubStage.Step, lineRuntimeStage.Step})
		stages = append(stages, lineHubStage, lineRuntimeStage, defsStage)
	}

	extraPolicies, steps := placement.Assemble(stages, place, crateTopologies)
	policies := []interface{}{crateStateKeepPolicy()}
	for _, p := range extraPolicies {
		policies = append(policies, p)
	}
	stepList := make([]interface{}, len(steps))
	for i, step := range steps {
		stepList[i] = step
	}
	spec := map[string]interface{}{
		"components": comps,
		"policies":   policies,
		"workflow": map[string]interface{}{
			"mode":  map[string]interface{}{"steps": string(workflowv1alpha1.WorkflowModeDAG)},
			"steps": stepList,
		},
	}
	return ownedApplication(parsed, records, spec)
}

// crateStateKeepPolicyName names the apply-once policy every owned
// Application carries.
const crateStateKeepPolicyName = "crate-state-keep"

// crateStateKeepPolicy is an apply-once policy that is switched off. A crate
// installed through an addon inherits addons.oam.dev/name from the addon
// Application, and the resource keeper treats any Application with that label
// and no apply-once policy as apply-once, which turns state keep off: deleted
// definitions, auxiliary objects and CRDs would not come back until the next
// workflow run. Declaring the policy, switched off, keeps state keep running
// whatever labels the Application inherits, as the addon renderer does for the
// addon Application (ensureAddonComponentStateKeepPolicy).
func crateStateKeepPolicy() map[string]interface{} {
	return map[string]interface{}{
		"name":       crateStateKeepPolicyName,
		"type":       v1alpha1.ApplyOncePolicyType,
		"properties": map[string]interface{}{"enable": false},
	}
}

// enabledLines returns the API versions to install: every line whose Enabled is
// true, sorted for a deterministic component order (and therefore a stable
// ApplicationRevision). Sorting is lexical, so v10 precedes v2; order between
// lines carries no meaning because lines are siblings under the XRD.
func enabledLines(parsed *crate.Crate) []string {
	out := make([]string, 0, len(parsed.Lines))
	for v, line := range parsed.Lines {
		if !line.Enabled {
			continue
		}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// toObjects widens a scope's auxiliary objects for the k8s-objects properties,
// preserving source order, and defaults each one's namespace to where the
// crate's definitions install.
//
// The default preserves where these objects landed before the owned Application
// moved to the system namespace: they installed beside the definitions they
// support, and they still do. An object naming its own namespace keeps it, as
// before. A cluster-scoped object is unaffected in practice, because the
// resource keeper strips the namespace from cluster-scoped manifests before it
// dispatches or deletes them.
func toObjects(aux []map[string]interface{}, namespace string) []interface{} {
	out := make([]interface{}, 0, len(aux))
	for _, obj := range aux {
		// Copy for the same reason stampIdentity does: the parsed Crate is
		// shared and may be cached.
		o := deepCopyMap(obj)
		meta, _ := o["metadata"].(map[string]interface{})
		if meta == nil {
			meta = map[string]interface{}{}
			o["metadata"] = meta
		}
		if ns, _ := meta["namespace"].(string); ns == "" {
			meta["namespace"] = namespace
		}
		out = append(out, o)
	}
	return out
}

// auxTier is an auxiliary tier: an objectsTier whose dependents wait until
// kstatus reads its objects ready, unless the scope's kstatus block turns
// that off. The objects the scope marks +kstatus=exclude are not checked.
// This is KEP-2.13's auxiliary readiness gate: a line's definitions install
// once what backs them is ready, not merely accepted.
func auxTier(name string, objects []interface{}, dependsOn string, ks crate.TierKStatus) map[string]interface{} {
	c := objectsTier(name, objects, dependsOn)
	if ks.Disabled {
		return c
	}
	block := map[string]interface{}{"enabled": true}
	if ks.Strict {
		block["strict"] = true
	}
	var exclude []interface{}
	for _, ref := range ks.Exclude {
		if holds(objects, ref) {
			exclude = append(exclude, map[string]interface{}{"group": ref.Group, "kind": ref.Kind, "name": ref.Name})
		}
	}
	if len(exclude) > 0 {
		block["exclude"] = exclude
	}
	c["properties"].(map[string]interface{})["kstatus"] = block
	return c
}

// holds reports whether objects include the one ref names.
func holds(objects []interface{}, ref crate.ObjectRef) bool {
	for _, o := range objects {
		if obj, ok := o.(map[string]interface{}); ok && crate.RefOf(obj) == ref {
			return true
		}
	}
	return false
}

// objectsTier wraps objects in a k8s-objects component, healthy once applied.
// A definitions tier is one of these as it stands; an auxiliary tier adds a
// kstatus check (auxTier).
func objectsTier(name string, objects []interface{}, dependsOn string) map[string]interface{} {
	c := map[string]interface{}{
		"name":       name,
		"type":       "k8s-objects",
		"properties": map[string]interface{}{"objects": objects},
	}
	if dependsOn != "" {
		c["dependsOn"] = []interface{}{dependsOn}
	}
	return c
}

// stampIdentity returns a copy of def carrying its crate identity: the
// {crate}-{apiVersion}-{name} object name, the installing namespace, the
// definition identity labels, the full-name annotation, and the spec identity
// fields. It copies rather than mutates because the parsed Crate is shared and
// may be cached.
//
// The namespace is written explicitly rather than inherited from the owned
// Application, because the two now differ: the Application is control-plane
// bookkeeping in the system namespace while its definitions install wherever
// the operator asked for them.
//
// A SourceDefinition's cache key is prefixed by its object name, so its
// template is re-keyed for the derived name.
func stampIdentity(def map[string]interface{}, crateName, apiVersion, namespace string) (map[string]interface{}, error) {
	out := deepCopyMap(def)

	meta, _ := out["metadata"].(map[string]interface{})
	if meta == nil {
		meta = map[string]interface{}{}
		out["metadata"] = meta
	}
	shortName, _ := meta["name"].(string)

	fullName := fmt.Sprintf("%s-%s-%s", crateName, apiVersion, shortName)
	meta["name"] = naming.DefinitionName(crateName, apiVersion, shortName)
	meta["namespace"] = namespace

	labels, _ := meta["labels"].(map[string]interface{})
	if labels == nil {
		labels = map[string]interface{}{}
		meta["labels"] = labels
	}
	labels[types.LabelDefinitionCrate] = crateName
	labels[types.LabelDefinitionCrateAPIVersion] = apiVersion
	labels[types.LabelDefinitionName] = naming.TruncateWithHash(shortName, naming.MaxLabelValueLen)
	labels[oam.LabelAddonName] = crateName

	annos, _ := meta["annotations"].(map[string]interface{})
	if annos == nil {
		annos = map[string]interface{}{}
		meta["annotations"] = annos
	}
	annos[types.AnnoDefinitionCrateFullName] = fullName

	spec, _ := out["spec"].(map[string]interface{})
	if spec == nil {
		spec = map[string]interface{}{}
		out["spec"] = spec
	}
	spec["crate"] = crateName
	spec["apiVersion"] = apiVersion

	if out["kind"] == v1beta1.SourceDefinitionKind {
		if err := rekeySource(out, meta["name"].(string), annos); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rekeySource stamps a SourceDefinition's cache key for name and records the
// rules it was stamped with.
func rekeySource(def map[string]interface{}, name string, annos map[string]interface{}) error {
	template, found, err := unstructured.NestedString(def, "spec", "schematic", "cue", "template")
	if err != nil || !found {
		return fmt.Errorf("source %s has no spec.schematic.cue.template", name)
	}
	rekeyed, rules, err := cachekey.Rekey(name, template)
	if err != nil {
		return fmt.Errorf("key the cache of source %s: %w", name, err)
	}
	if err := unstructured.SetNestedField(def, rekeyed, "spec", "schematic", "cue", "template"); err != nil {
		return err
	}
	annos[cachekey.RulesAnnotation] = rules.Hash
	annos[cachekey.RulesVersionAnnotation] = rules.Version
	return nil
}

// deepCopyMap copies nested maps and slices so stamping never writes through to
// the fetched Crate.
func deepCopyMap(in map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(in))
	for k, v := range in {
		out[k] = deepCopyValue(v)
	}
	return out
}

func deepCopyValue(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		return deepCopyMap(t)
	case []interface{}:
		out := make([]interface{}, len(t))
		for i, e := range t {
			out[i] = deepCopyValue(e)
		}
		return out
	case []map[string]interface{}:
		out := make([]interface{}, len(t))
		for i, e := range t {
			out[i] = deepCopyMap(e)
		}
		return out
	default:
		return v
	}
}
