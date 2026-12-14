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

package appfile

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
)

// claiming marks obj as replacing olds, as FromCUE stamps it.
func claiming(t *testing.T, obj client.Object, olds ...string) client.Object {
	t.Helper()
	labels, value, err := naming.ReplacesStamp(olds)
	require.NoError(t, err)
	l := obj.GetLabels()
	if l == nil {
		l = map[string]string{}
	}
	for k, v := range labels {
		l[k] = v
	}
	obj.SetLabels(l)
	a := obj.GetAnnotations()
	if a == nil {
		a = map[string]string{}
	}
	a[naming.AnnoReplacesKey] = value
	obj.SetAnnotations(a)
	return obj
}

func TestResolveTypeFollowsAClaimOnAMiss(t *testing.T) {
	for _, capType := range []types.CapType{
		types.TypeComponentDefinition, types.TypeTrait, types.TypePolicy, types.TypeWorkflowStep, types.TypeSource,
	} {
		t.Run(string(capType), func(t *testing.T) {
			cli := resolutionClient(t, claiming(t, crateDefinitionOf(capType, oam.SystemDefinitionNamespace, "kserve", "v1", "inference"), "kserve-inference"))
			got, err := ResolveType(appCtx(), cli, "kserve-inference", capType)
			require.NoError(t, err)
			assert.Equal(t, Resolution{Name: "kserve-v1-inference", ReplacedBy: "kserve/v1/inference"}, got)

			name, err := ResolveCrateType(appCtx(), cli, "kserve-inference", capType)
			require.NoError(t, err)
			assert.Equal(t, "kserve-v1-inference", name)
		})
	}
}

func TestResolveTypeFollowsAClaimOnACrateReference(t *testing.T) {
	cli := resolutionClient(t, claiming(t, definitionOf(types.TypeComponentDefinition, oam.SystemDefinitionNamespace, "web-next", nil), "kit/v1/web"))
	got, err := ResolveType(appCtx(), cli, "kit/v1/web", types.TypeComponentDefinition)
	require.NoError(t, err)
	assert.Equal(t, Resolution{Name: "web-next", ReplacedBy: "web-next"}, got)
}

func TestResolveTypeRefusesTwoClaimers(t *testing.T) {
	cli := resolutionClient(t,
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "b-scaler", nil), "scaler"),
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "a-scaler", nil), "scaler"),
	)
	_, err := ResolveType(appCtx(), cli, "scaler", types.TypeTrait)
	require.Error(t, err)
	assert.True(t, IsTypeReferenceError(err))
	assert.Contains(t, err.Error(), `more than one definition replaces "scaler": a-scaler, b-scaler`)
}

// A type a definition replaces follows the replacement while the old
// definition is still installed: only a pin keeps rendering the old one.
func TestResolveTypeRedirectsWhileTheReplacedDefinitionIsInstalled(t *testing.T) {
	cli := resolutionClient(t,
		definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler", nil),
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil), "scaler"),
	)
	got, err := ResolveType(appCtx(), cli, "scaler", types.TypeTrait)
	require.NoError(t, err)
	assert.Equal(t, Resolution{Name: "scaler-next", ReplacedBy: "scaler-next"}, got)

	got, err = ResolveType(appCtx(), cli, "scaler@v1", types.TypeTrait)
	require.NoError(t, err)
	assert.Equal(t, "scaler@v1", got.Name, "a pin is never redirected")
}

// One hop: a claimer that is itself claimed is not followed further.
func TestResolveTypeFollowsOneHop(t *testing.T) {
	cli := resolutionClient(t,
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-v2", nil), "scaler"),
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-v3", nil), "scaler-v2"),
	)
	got, err := ResolveType(appCtx(), cli, "scaler", types.TypeTrait)
	require.NoError(t, err)
	assert.Equal(t, "scaler-v2", got.Name)
}

func TestResolveTypeNeverRedirectsAPin(t *testing.T) {
	allowCrateRevisionPins(t)
	cli := resolutionClient(t,
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil), "scaler"),
		claiming(t, crateDefinitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "kit", "v2", "scaler"), "kit/v1/scaler"),
	)
	for _, pinned := range []string{"scaler@v1", "kit/v1/scaler@v1"} {
		got, err := ResolveType(appCtx(), cli, pinned, types.TypeTrait)
		require.NoError(t, err, pinned)
		assert.Empty(t, got.ReplacedBy, pinned)
	}
}

func TestResolveTypeIgnoresAClaimOfAnotherKind(t *testing.T) {
	cli := resolutionClient(t, claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil), "scaler"))
	got, err := ResolveType(appCtx(), cli, "scaler", types.TypeComponentDefinition)
	require.NoError(t, err)
	assert.Equal(t, Resolution{Name: "scaler"}, got, "a miss is left to the caller")
}

func TestResolveTypeSearchesTheAppNamespaceFirst(t *testing.T) {
	cli := resolutionClient(t,
		claiming(t, definitionOf(types.TypeTrait, appNS, "team-scaler", nil), "scaler"),
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil), "scaler"),
		claiming(t, definitionOf(types.TypeTrait, "team-b", "other-scaler", nil), "scaler"),
	)
	got, err := ResolveType(appCtx(), cli, "scaler", types.TypeTrait)
	require.NoError(t, err)
	assert.Equal(t, "team-scaler", got.Name)

	got, err = ResolveType(oamutil.SetNamespaceInCtx(context.Background(), "team-c"), cli, "scaler", types.TypeTrait)
	require.NoError(t, err)
	assert.Equal(t, "scaler-next", got.Name, "another team's namespace is never searched")
}

func TestResolveTypeRefusesAnInconsistentClaimer(t *testing.T) {
	obj := claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil), "scaler", "sizer")
	obj.SetAnnotations(map[string]string{naming.AnnoReplacesKey: "sizer"})
	_, err := ResolveType(appCtx(), resolutionClient(t, obj), "scaler", types.TypeTrait)
	require.Error(t, err)
	assert.True(t, IsTypeReferenceError(err))
	assert.Contains(t, err.Error(), `TraitDefinition vela-system/scaler-next claims "scaler" but its replaces labels and annotation disagree: label replaces.definition.oam.dev/scaler matches no name in annotation definition.oam.dev/replaces`)
}

// A plain name can spell another name's digested label key, so a label match
// alone is no claim: the annotation is what tells them apart.
func TestCheckClaimRefusesALabelMatchTheAnnotationDoesNotName(t *testing.T) {
	spelled := strings.TrimPrefix(naming.ReplacesLabel("kit/v1/web"), naming.LabelReplacesPrefix)
	require.Equal(t, naming.ReplacesLabel("kit/v1/web"), naming.ReplacesLabel(spelled), "the two names share a label key")
	obj := claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "web-next", nil), spelled)
	err := checkClaim(obj, "TraitDefinition", "kit/v1/web")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `TraitDefinition vela-system/web-next carries the replaces label for "kit/v1/web" but its annotation definition.oam.dev/replaces names `+spelled)
}

func TestResolveTypeSkipsTheCrateHintWhenAClaimResolves(t *testing.T) {
	cli := resolutionClient(t,
		crateDefinitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "kit", "v1", "scaler"),
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil), "scaler"),
	)
	got, err := ResolveType(appCtx(), cli, "scaler", types.TypeTrait)
	require.NoError(t, err)
	assert.Equal(t, "scaler-next", got.Name)
}

func TestResolveTypeReadsAFailedClaimSearchAsAMiss(t *testing.T) {
	cli := faultyReader{Reader: resolutionClient(t), listErr: func([]client.ListOption) error { return errors.New("apiserver unavailable") }}
	got, err := ResolveType(appCtx(), cli, "scaler", types.TypeTrait)
	require.NoError(t, err, "the caller reports the not-found")
	assert.Equal(t, Resolution{Name: "scaler"}, got)
}

func TestGetTypeDefinitionReadsTheClaimer(t *testing.T) {
	cli := resolutionClient(t, claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil), "scaler"))
	td := &v1beta1.TraitDefinition{}
	require.NoError(t, GetTypeDefinition(appCtx(), cli, td, "scaler", types.TypeTrait, nil))
	assert.Equal(t, "scaler-next", td.Name)
}

func TestResolveTypeFollowsAWorkloadDefinitionClaim(t *testing.T) {
	cli := resolutionClient(t, claiming(t, definitionOf(types.TypeWorkload, oam.SystemDefinitionNamespace, "worker-next", nil), "worker"))
	for _, capType := range []types.CapType{types.TypeWorkload, types.TypeComponentDefinition} {
		got, err := ResolveType(appCtx(), cli, "worker", capType)
		require.NoError(t, err, capType)
		assert.Equal(t, Resolution{Name: "worker-next", ReplacedBy: "worker-next"}, got, capType)
	}
}

// A component type names a ComponentDefinition or a WorkloadDefinition, and
// either, by its exact name, wins over a claim.
// A WorkloadDefinition still installed under a replaced component type is
// redirected as a ComponentDefinition is.
func TestResolveTypeRedirectsAnInstalledWorkloadDefinition(t *testing.T) {
	cli := resolutionClient(t,
		definitionOf(types.TypeWorkload, oam.SystemDefinitionNamespace, "worker", nil),
		claiming(t, definitionOf(types.TypeComponentDefinition, oam.SystemDefinitionNamespace, "worker-next", nil), "worker"),
	)
	got, err := ResolveType(appCtx(), cli, "worker", types.TypeComponentDefinition)
	require.NoError(t, err)
	assert.Equal(t, Resolution{Name: "worker-next", ReplacedBy: "worker-next"}, got)
}

func TestResolveTypeRefusesAClaimerOfEachComponentKind(t *testing.T) {
	cli := resolutionClient(t,
		claiming(t, definitionOf(types.TypeWorkload, oam.SystemDefinitionNamespace, "worker-a", nil), "worker"),
		claiming(t, definitionOf(types.TypeComponentDefinition, oam.SystemDefinitionNamespace, "worker-b", nil), "worker"),
	)
	_, err := ResolveType(appCtx(), cli, "worker", types.TypeComponentDefinition)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "more than one definition replaces \"worker\": worker-a, worker-b")
}

// Claims are searched where exact names are: the app namespace, the
// X-definition namespace, then vela-system.
func TestResolveTypeSearchesTheXDefinitionNamespace(t *testing.T) {
	cli := resolutionClient(t,
		claiming(t, definitionOf(types.TypeTrait, "defs", "defs-scaler", nil), "scaler"),
		claiming(t, definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil), "scaler"),
	)
	ctx := context.WithValue(appCtx(), oamutil.XDefinitionNamespace, "defs")
	got, err := ResolveType(ctx, cli, "scaler", types.TypeTrait)
	require.NoError(t, err)
	assert.Equal(t, "defs-scaler", got.Name)
}

// A definition whose annotation claims a type its labels do not is refused
// when the type matches nothing, not skipped.
func TestResolveTypeRefusesAnAnnotationWithoutItsLabel(t *testing.T) {
	obj := definitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "scaler-next", nil)
	obj.SetAnnotations(map[string]string{naming.AnnoReplacesKey: "scaler"})
	_, err := ResolveType(appCtx(), resolutionClient(t, obj), "scaler", types.TypeTrait)
	require.Error(t, err)
	assert.True(t, IsTypeReferenceError(err))
	assert.Contains(t, err.Error(), `TraitDefinition vela-system/scaler-next claims "scaler" but its replaces labels and annotation disagree`)
}
