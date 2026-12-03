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
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/policy"
)

// definition builds a minimal ComponentDefinition map as the parser produces it.
func definition(name string) map[string]interface{} {
	return map[string]interface{}{
		"apiVersion": "core.oam.dev/v1beta1",
		"kind":       "ComponentDefinition",
		"metadata":   map[string]interface{}{"name": name},
		"spec":       map[string]interface{}{},
	}
}

// auxObject builds a minimal auxiliary object of the given kind. The apiVersion
// is a placeholder: the renderer reads neither it nor the kind, and passes every
// object through untouched. Tests name a kind only where it makes the fixture
// easier to read, or where one asserts that several kinds share a tier.
func auxObject(kind, name string) map[string]interface{} {
	return map[string]interface{}{
		"apiVersion": "example.com/v1",
		"kind":       kind,
		"metadata":   map[string]interface{}{"name": name},
	}
}

// fixtureCrate is an s3 crate with a crate-wide auxiliary XRD and one
// enabled line carrying an auxiliary Composition and one definition.
func fixtureCrate() *crate.Crate {
	return &crate.Crate{
		Name:      "s3",
		Version:   "1.0.0",
		Auxiliary: []map[string]interface{}{auxObject("CompositeResourceDefinition", "xbuckets.aws.platform.io")},
		Lines: map[string]crate.Line{
			"v1": {
				APIVersion:  "v1",
				Enabled:     true,
				Auxiliary:   []map[string]interface{}{auxObject("Composition", "xbuckets-v1")},
				Definitions: []map[string]interface{}{definition("bucket")},
			},
		},
	}
}

// components returns the owned Application's spec.components as typed maps.
func components(t *testing.T, app map[string]interface{}) []map[string]interface{} {
	t.Helper()
	spec, ok := app["spec"].(map[string]interface{})
	require.True(t, ok, "app has no spec")
	raw, ok := spec["components"].([]interface{})
	require.True(t, ok, "app has no spec.components")
	out := make([]map[string]interface{}, 0, len(raw))
	for _, c := range raw {
		m, ok := c.(map[string]interface{})
		require.True(t, ok)
		out = append(out, m)
	}
	return out
}

func TestRenderApplication_OwnedApplicationShape(t *testing.T) {
	app, err := RenderApplication(fixtureCrate(), "", nil)
	require.NoError(t, err)

	require.Equal(t, "core.oam.dev/v1beta1", app["apiVersion"])
	require.Equal(t, "Application", app["kind"])
	meta, ok := app["metadata"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "crate-s3", meta["name"])

	comps := components(t, app)
	require.Len(t, comps, 3)
	require.Equal(t, "s3-aux", comps[0]["name"])
	require.Equal(t, "s3-v1-aux", comps[1]["name"])
	require.Equal(t, "s3-v1-defs", comps[2]["name"])
}

// TestRenderApplication_StampsResolvedVersionAnnotation asserts the owned
// Application carries the concrete crate package version (from the parsed
// crate's own _crate.cue) as an annotation, so a cluster reader sees the
// installed version without the CLI -- including when a "latest" request
// resolved to a specific tag, since parsed.Version is always the tag that was
// actually fetched, never the raw request.
func TestRenderApplication_StampsResolvedVersionAnnotation(t *testing.T) {
	app, err := RenderApplication(fixtureCrate(), "", nil)
	require.NoError(t, err)

	meta := app["metadata"].(map[string]interface{})
	annos, ok := meta["annotations"].(map[string]interface{})
	require.True(t, ok, "owned app has no metadata.annotations")
	require.Equal(t, "1.0.0", annos[types.AnnoCrateVersion])
}

// The owned Application records every line and whether it installed, so the
// vela-app source and kubectl show what a crate decided.
func TestRenderApplicationRecordsTheEnabledLines(t *testing.T) {
	lines := map[string]crate.Line{
		"v1": {APIVersion: "v1", Enabled: false},
		"v2": {APIVersion: "v2", Enabled: true},
	}
	flat := &crate.Crate{Name: "crossplane", Version: "1.0.0", Lines: lines}
	partitioned := &crate.Crate{Name: "crossplane", Version: "1.0.0", Lines: lines, Placement: oam.PlacementRuntime}
	for name, tc := range map[string]struct {
		parsed *crate.Crate
		place  *v1alpha1.Placement
	}{
		"flat":        {parsed: flat},
		"partitioned": {parsed: partitioned, place: &v1alpha1.Placement{Clusters: []string{"spoke"}}},
	} {
		app, err := RenderApplication(tc.parsed, "", tc.place)
		require.NoError(t, err, name)
		require.NoError(t, err)
		annos := app["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
		require.Equal(t, `{"v1":false,"v2":true}`, annos[types.AnnoCrateLines], name)
	}
}

func TestRenderApplication_DefaultsToVelaSystemWithLabel(t *testing.T) {
	app, err := RenderApplication(&crate.Crate{Name: "s3"}, "", nil)
	require.NoError(t, err)

	meta := app["metadata"].(map[string]interface{})
	require.Equal(t, types.DefaultKubeVelaNS, meta["namespace"])
	require.Equal(t, "crate-s3", meta["name"])

	labels := meta["labels"].(map[string]interface{})
	require.Equal(t, "s3", labels[types.LabelDefinitionCrate])
}

// TestRenderApplication_OwnedApplicationStaysInVelaSystem asserts the split the
// namespace parameter describes: the definitions install where the operator
// asked for them, while the Application that installs them stays with the
// control plane.
func TestRenderApplication_OwnedApplicationStaysInVelaSystem(t *testing.T) {
	app, err := RenderApplication(fixtureCrate(), "team-a", nil)
	require.NoError(t, err)

	meta := app["metadata"].(map[string]interface{})
	require.Equal(t, types.DefaultKubeVelaNS, meta["namespace"])
	require.Equal(t, "crate-s3", meta["name"])

	var defs []interface{}
	for _, c := range components(t, app) {
		if c["name"] == "s3-v1-defs" {
			defs = c["properties"].(map[string]interface{})["objects"].([]interface{})
		}
	}
	require.Len(t, defs, 1)
	defMeta := defs[0].(map[string]interface{})["metadata"].(map[string]interface{})
	require.Equal(t, "team-a", defMeta["namespace"])
}

// TestRenderApplication_OwnedApplicationNameIgnoresTheNamespace pins the
// install-once-cluster-wide rule: one crate is one owned Application whatever
// namespace its definitions target. Deriving a per-namespace name here would
// quietly allow a crate to be installed twice; keeping one name is what makes
// the second install fail against the first's claim on the object.
func TestRenderApplication_OwnedApplicationNameIgnoresTheNamespace(t *testing.T) {
	a, err := RenderApplication(fixtureCrate(), "team-a", nil)
	require.NoError(t, err)
	b, err := RenderApplication(fixtureCrate(), "team-b", nil)
	require.NoError(t, err)

	require.Equal(t,
		a["metadata"].(map[string]interface{})["name"],
		b["metadata"].(map[string]interface{})["name"])
	require.Equal(t, "crate-s3", a["metadata"].(map[string]interface{})["name"])
}

// TestRenderApplication_AuxiliaryDefaultsToTheDefinitionNamespace asserts the
// auxiliary objects still install beside the definitions they support rather
// than following the owned Application into vela-system, and that an object
// naming its own namespace keeps it.
func TestRenderApplication_AuxiliaryDefaultsToTheDefinitionNamespace(t *testing.T) {
	parsed := fixtureCrate()
	pinned := auxObject("ConfigMap", "pinned")
	pinned["metadata"].(map[string]interface{})["namespace"] = "elsewhere"
	parsed.Auxiliary = append(parsed.Auxiliary, pinned)

	app, err := RenderApplication(parsed, "team-a", nil)
	require.NoError(t, err)

	var objs []interface{}
	for _, c := range components(t, app) {
		if c["name"] == "s3-aux" {
			objs = c["properties"].(map[string]interface{})["objects"].([]interface{})
		}
	}
	require.Len(t, objs, 2)

	byName := map[string]map[string]interface{}{}
	for _, o := range objs {
		m := o.(map[string]interface{})["metadata"].(map[string]interface{})
		byName[m["name"].(string)] = m
	}
	require.Equal(t, "team-a", byName["xbuckets.aws.platform.io"]["namespace"])
	require.Equal(t, "elsewhere", byName["pinned"]["namespace"])
}

// twoLineCrate ships v1 and v2, both with an auxiliary Composition and a
// definition.
func twoLineCrate(v1Enabled, v2Enabled bool) *crate.Crate {
	line := func(v string, enabled bool) crate.Line {
		return crate.Line{
			APIVersion:  v,
			Enabled:     enabled,
			Auxiliary:   []map[string]interface{}{auxObject("Composition", "xbuckets-"+v)},
			Definitions: []map[string]interface{}{definition("bucket")},
		}
	}
	return &crate.Crate{
		Name:      "s3",
		Version:   "1.0.0",
		Auxiliary: []map[string]interface{}{auxObject("CompositeResourceDefinition", "xbuckets.aws.platform.io")},
		Lines: map[string]crate.Line{
			"v1": line("v1", v1Enabled),
			"v2": line("v2", v2Enabled),
		},
	}
}

func names(comps []map[string]interface{}) []string {
	out := make([]string, 0, len(comps))
	for _, c := range comps {
		out = append(out, c["name"].(string))
	}
	return out
}

func TestRenderApplication_BothEnabledLinesInstall(t *testing.T) {
	app, err := RenderApplication(twoLineCrate(true, true), "", nil)
	require.NoError(t, err)

	require.Equal(t, []string{
		"s3-aux",
		"s3-v1-aux", "s3-v1-defs",
		"s3-v2-aux", "s3-v2-defs",
	}, names(components(t, app)))
}

func TestRenderApplication_DisabledLineIsSkipped(t *testing.T) {
	app, err := RenderApplication(twoLineCrate(false, true), "", nil)
	require.NoError(t, err)

	got := names(components(t, app))
	require.Equal(t, []string{"s3-aux", "s3-v2-aux", "s3-v2-defs"}, got)
	require.NotContains(t, got, "s3-v1-defs")
}

func TestRenderApplication_LinesAreSiblingsNotAChain(t *testing.T) {
	parsed := twoLineCrate(true, true)
	parsed.Placement = oam.PlacementHub
	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	byName := map[string]map[string]interface{}{}
	for _, c := range components(t, app) {
		byName[c["name"].(string)] = c
	}

	// Both lines hang off the crate-level auxiliary tier; v2 must not wait on v1.
	require.Equal(t, []interface{}{"s3-aux"}, byName["s3-v1-aux"]["dependsOn"])
	require.Equal(t, []interface{}{"s3-aux"}, byName["s3-v2-aux"]["dependsOn"])
	require.Equal(t, []interface{}{"s3-v1-aux"}, byName["s3-v1-defs"]["dependsOn"])
	require.Equal(t, []interface{}{"s3-v2-aux"}, byName["s3-v2-defs"]["dependsOn"])
	// The first tier depends on nothing.
	require.NotContains(t, byName["s3-aux"], "dependsOn")
}

func TestRenderApplication_NoCrateAuxiliaryOmitsThatTier(t *testing.T) {
	parsed := fixtureCrate()
	parsed.Auxiliary = nil

	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	comps := components(t, app)
	require.Equal(t, []string{"s3-v1-aux", "s3-v1-defs"}, names(comps))
	// With no crate-level tier above it, the line's auxiliary tier
	// depends on nothing.
	require.NotContains(t, comps[0], "dependsOn")
}

func TestRenderApplication_NoLineAuxiliaryOmitsThatTier(t *testing.T) {
	parsed := fixtureCrate()
	parsed.Placement = oam.PlacementHub
	line := parsed.Lines["v1"]
	line.Auxiliary = nil
	parsed.Lines["v1"] = line

	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	comps := components(t, app)
	require.Equal(t, []string{"s3-aux", "s3-v1-defs"}, names(comps))
	// The definitions tier falls back to the crate-level auxiliary tier.
	require.Equal(t, []interface{}{"s3-aux"}, comps[1]["dependsOn"])
}

func TestRenderApplication_CrateWithoutAuxiliaryIsDefinitionsOnly(t *testing.T) {
	parsed := fixtureCrate()
	parsed.Auxiliary = nil
	line := parsed.Lines["v1"]
	line.Auxiliary = nil
	parsed.Lines["v1"] = line

	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	comps := components(t, app)
	require.Equal(t, []string{"s3-v1-defs"}, names(comps))
	require.NotContains(t, comps[0], "dependsOn")
}

func TestRenderApplication_AllLinesDisabledYieldsOnlyTheCrateAuxiliaryTier(t *testing.T) {
	app, err := RenderApplication(twoLineCrate(false, false), "", nil)
	require.NoError(t, err)

	require.Equal(t, []string{"s3-aux"}, names(components(t, app)))
}

// TestRenderApplication_TierNamesComeFromTheMapKey documents current behaviour,
// not desired behaviour. The parser keys Lines by the apiVersion declared inside
// v<N>/_version.cue and never checks it against the directory name, so a v1/
// directory whose _version.cue says "v9beta1" lands under that key. The render
// iterates the map, so the mismatch surfaces as tiers named for the declared
// version rather than the directory. Recorded so the behaviour is visible if
// someone hits it; fixing the parser is tracked separately.
func TestRenderApplication_TierNamesComeFromTheMapKey(t *testing.T) {
	parsed := fixtureCrate()
	line := parsed.Lines["v1"]
	delete(parsed.Lines, "v1")
	parsed.Lines["v9beta1"] = line // declared apiVersion disagreed with the directory

	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	require.Equal(t, []string{"s3-aux", "s3-v9beta1-aux", "s3-v9beta1-defs"}, names(components(t, app)))
}

// TestRenderApplication_TiersWaitOnNothing asserts no tier carries a readiness
// gate. Every tier is a plain k8s-objects component, healthy once its objects
// are applied, so the tier beneath it proceeds immediately rather than waiting
// for anything to report ready.
func TestRenderApplication_TiersWaitOnNothing(t *testing.T) {
	app, err := RenderApplication(fixtureCrate(), "", nil)
	require.NoError(t, err)

	for _, c := range components(t, app) {
		require.Equal(t, "k8s-objects", c["type"])
		props := c["properties"].(map[string]interface{})
		require.NotContains(t, props, "readyConditionType", "tier %s carries a readiness gate", c["name"])
	}
}

// TestRenderApplication_OneTierPerScopeRegardlessOfKind covers a scope shipping
// several kinds in the same auxiliary/ folder. They all land in a single tier in
// source order: no kind is singled out, which is what lets a crate carry KRO
// ResourceGraphDefinitions, plain CRDs, or anything else without the renderer
// knowing about them.
func TestRenderApplication_OneTierPerScopeRegardlessOfKind(t *testing.T) {
	parsed := fixtureCrate()
	parsed.Auxiliary = []map[string]interface{}{
		auxObject("CompositeResourceDefinition", "xbuckets.aws.platform.io"),
		auxObject("ConfigMap", "s3-defaults"),
	}

	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	comps := components(t, app)
	require.Equal(t, []string{"s3-aux", "s3-v1-aux", "s3-v1-defs"}, names(comps))

	byName := map[string]map[string]interface{}{}
	for _, c := range comps {
		byName[c["name"].(string)] = c
	}
	objects := byName["s3-aux"]["properties"].(map[string]interface{})["objects"].([]interface{})
	require.Len(t, objects, 2, "both objects share one tier")
	require.Equal(t, "CompositeResourceDefinition", objects[0].(map[string]interface{})["kind"])
	require.Equal(t, "ConfigMap", objects[1].(map[string]interface{})["kind"], "source order is preserved")

	require.Equal(t, []plannedStep{
		{"deploy-crate-runtime", "crate-runtime", []interface{}{"s3-aux"}, nil},
		{"deploy-crate-v1-runtime", "crate-runtime", []interface{}{"s3-v1-aux"}, []interface{}{"deploy-crate-runtime"}},
		{"deploy-crate-v1-definitions", "crate-hub", []interface{}{"s3-v1-defs"}, []interface{}{"deploy-crate-runtime", "deploy-crate-v1-runtime"}},
	}, stepPlan(t, app))
}

func TestRenderApplication_StampsDefinitionIdentity(t *testing.T) {
	app, err := RenderApplication(fixtureCrate(), "", nil)
	require.NoError(t, err)

	var defs []interface{}
	for _, c := range components(t, app) {
		if c["name"] == "s3-v1-defs" {
			defs = c["properties"].(map[string]interface{})["objects"].([]interface{})
		}
	}
	require.Len(t, defs, 1)
	def := defs[0].(map[string]interface{})

	meta := def["metadata"].(map[string]interface{})
	require.Equal(t, "s3-v1-bucket", meta["name"])
	// Written explicitly, not inherited: the owned Application's namespace and
	// the definitions' namespace are no longer the same thing.
	require.Equal(t, types.DefaultKubeVelaNS, meta["namespace"])

	labels := meta["labels"].(map[string]interface{})
	require.Equal(t, "s3", labels[types.LabelDefinitionCrate])
	require.Equal(t, "v1", labels[types.LabelDefinitionCrateAPIVersion])
	require.Equal(t, "bucket", labels[types.LabelDefinitionName])
	require.Equal(t, "s3", labels[oam.LabelAddonName])

	annos := meta["annotations"].(map[string]interface{})
	require.Equal(t, "s3-v1-bucket", annos[types.AnnoDefinitionCrateFullName])

	spec := def["spec"].(map[string]interface{})
	require.Equal(t, "s3", spec["crate"])
	require.Equal(t, "v1", spec["apiVersion"])
}

func TestRenderApplication_DoesNotMutateTheFetchedCrate(t *testing.T) {
	parsed := fixtureCrate()
	_, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	// The parsed Crate is shared and may be cached; the render must copy.
	original := parsed.Lines["v1"].Definitions[0]["metadata"].(map[string]interface{})
	require.Equal(t, "bucket", original["name"])
	require.NotContains(t, original, "labels")

	// Auxiliary objects are copied for the same reason: the render defaults
	// their namespace, and must not write that back through the shared Crate.
	originalAux := parsed.Auxiliary[0]["metadata"].(map[string]interface{})
	require.NotContains(t, originalAux, "namespace")
}

func TestRenderApplication_TruncatesLongNamesWithAStableHash(t *testing.T) {
	long := strings.Repeat("a", 300)
	parsed := fixtureCrate()
	line := parsed.Lines["v1"]
	line.Definitions = []map[string]interface{}{definition(long)}
	parsed.Lines["v1"] = line

	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	app2, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	nameOf := func(a map[string]interface{}) string {
		for _, c := range components(t, a) {
			if c["name"] == "s3-v1-defs" {
				objs := c["properties"].(map[string]interface{})["objects"].([]interface{})
				return objs[0].(map[string]interface{})["metadata"].(map[string]interface{})["name"].(string)
			}
		}
		return ""
	}

	got := nameOf(app)
	require.Len(t, got, 253, "an over-long name is truncated to the Kubernetes limit")
	require.Equal(t, got, nameOf(app2), "the hash suffix must be stable across renders")

	// The full name survives on the annotation even when the object name cannot hold it.
	for _, c := range components(t, app) {
		if c["name"] == "s3-v1-defs" {
			objs := c["properties"].(map[string]interface{})["objects"].([]interface{})
			meta := objs[0].(map[string]interface{})["metadata"].(map[string]interface{})
			annos := meta["annotations"].(map[string]interface{})
			require.Equal(t, "s3-v1-"+long, annos[types.AnnoDefinitionCrateFullName])

			// The name label value stays within the Kubernetes 63-char label limit,
			// so the definitions tier can apply even for an over-long definition name.
			nameLabel := meta["labels"].(map[string]interface{})[types.LabelDefinitionName].(string)
			require.LessOrEqual(t, len(nameLabel), 63)
		}
	}
}

// The owned Application declares apply-once switched off. A crate installed
// through an addon inherits addons.oam.dev/name from the addon Application, and
// the resource keeper treats a labelled Application with no apply-once policy
// as apply-once, which skips state keep; with the policy declared, that rule
// does not apply and hand-deleted objects are restored on the next resync.
func TestRenderApplication_DeclaresApplyOnceOff(t *testing.T) {
	raw, err := RenderApplication(fixtureCrate(), "", nil)
	require.NoError(t, err)

	var app v1beta1.Application
	require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &app))
	// What the addon Application stamps onto everything it dispatches.
	app.SetLabels(map[string]string{oam.LabelAddonName: "widget-platform"})

	require.Equal(t, crateStateKeepPolicyName, app.Spec.Policies[0].Name)
	spec, err := policy.ParsePolicy[v1alpha1.ApplyOncePolicySpec](&app)
	require.NoError(t, err)
	require.NotNil(t, spec, "an explicit policy, so the resource keeper's implicit apply-once for addon-labelled Applications does not apply")
	require.False(t, spec.Enable)
}

// The owned Application carries a publishVersion of its own, so it never takes
// the installing Application's: crate-<name>-<version>-<hash8 of its spec>,
// the same on every render of one spec and new when the spec changes.
func TestRenderApplicationStampsItsOwnPublishVersion(t *testing.T) {
	publishVersion := func(app map[string]interface{}) string {
		v, _ := app["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})[oam.AnnotationPublishVersion].(string)
		return v
	}
	for name, place := range map[string]*v1alpha1.Placement{"one tier": nil, "split by placement": {Clusters: []string{"spoke"}}} {
		t.Run(name, func(t *testing.T) {
			first, err := RenderApplication(fixtureCrate(), "", place)
			require.NoError(t, err)
			again, err := RenderApplication(fixtureCrate(), "", place)
			require.NoError(t, err)
			require.Regexp(t, `^crate-s3-1\.0\.0-[0-9a-f]{8}$`, publishVersion(first))
			require.Equal(t, publishVersion(first), publishVersion(again))

			changed := fixtureCrate()
			changed.Lines["v1"].Definitions[0]["spec"] = map[string]interface{}{"changed": true}
			other, err := RenderApplication(changed, "", place)
			require.NoError(t, err)
			require.Regexp(t, `^crate-s3-1\.0\.0-[0-9a-f]{8}$`, publishVersion(other))
			require.NotEqual(t, publishVersion(first), publishVersion(other))
		})
	}
}
