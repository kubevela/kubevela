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

package query

import (
	"context"
	"sort"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/query"
)

func fluxLabelled(ns, name string, labels map[string]string) client.Object {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels}}
}

func childNames(items []unstructured.Unstructured) []string {
	var out []string
	for _, i := range items {
		out = append(out, i.GetNamespace()+"/"+i.GetName())
	}
	sort.Strings(out)
	return out
}

func fluxParent(t *testing.T, apiVersion, kind string, obj map[string]interface{}) unstructured.Unstructured {
	t.Helper()
	u := unstructured.Unstructured{Object: obj}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace("team-a")
	u.SetName("shop")
	return u
}

// A HelmRelease's or Kustomization's children are found by two labels anyone can set. An
// object carrying them in a namespace the release does not deploy to, or one a Kustomization's
// inventory does not list, is not its child: it would otherwise join the victim's resource tree,
// endpoints and log targets.
func TestFluxChildrenAreOnlyWhatTheReleaseManages(t *testing.T) {
	require.Equal(t, legacy.Off, query.LegacyFluxTreeLabels, "off by default")
	prev := query.LegacyFluxTreeLabels
	t.Cleanup(func() { query.LegacyFluxTreeLabels = prev })
	query.LegacyFluxTreeLabels = legacy.Off
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	hrLabels := map[string]string{"helm.toolkit.fluxcd.io/name": "shop", "helm.toolkit.fluxcd.io/namespace": "team-a"}
	ksLabels := map[string]string{"kustomize.toolkit.fluxcd.io/name": "shop", "kustomize.toolkit.fluxcd.io/namespace": "team-a"}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		fluxLabelled("team-a", "web", hrLabels), fluxLabelled("apps", "api", hrLabels),
		fluxLabelled("apps-old", "legacy", hrLabels), fluxLabelled("evil", "aaa-inject", hrLabels),
		fluxLabelled("team-a", "ks-web", ksLabels), fluxLabelled("team-a", "ks-planted", ksLabels),
		fluxLabelled("evil", "aaa-ks-inject", ksLabels),
	).Build()
	deploy := ResourceType{APIVersion: "apps/v1", Kind: "Deployment"}
	ctx := context.Background()

	hr := fluxParent(t, "helm.toolkit.fluxcd.io/v2", "HelmRelease", map[string]interface{}{
		"spec":   map[string]interface{}{"targetNamespace": "apps"},
		"status": map[string]interface{}{"history": []interface{}{map[string]interface{}{"namespace": "apps-old"}}},
	})
	got, err := listItemByRule(ctx, cli, deploy, hr, nil, helmRelease2AnyListOption, true)
	require.NoError(t, err)
	require.Equal(t, []string{"apps-old/legacy", "apps/api", "team-a/web"}, childNames(got),
		"its namespace, targetNamespace and the namespaces of its history; not evil")

	ks := fluxParent(t, "kustomize.toolkit.fluxcd.io/v1", "Kustomization", map[string]interface{}{
		"status": map[string]interface{}{"inventory": map[string]interface{}{"entries": []interface{}{
			map[string]interface{}{"id": "team-a_ks-web_apps_Deployment", "v": "v1"},
		}}},
	})
	got, err = listItemByRule(ctx, cli, deploy, ks, nil, kustomization2AnyListOption, true)
	require.NoError(t, err)
	require.Equal(t, []string{"team-a/ks-web"}, childNames(got), "only what its inventory lists")

	noInventory := fluxParent(t, "kustomize.toolkit.fluxcd.io/v1", "Kustomization", map[string]interface{}{})
	got, err = listItemByRule(ctx, cli, deploy, noInventory, nil, kustomization2AnyListOption, true)
	require.NoError(t, err)
	require.Equal(t, []string{"team-a/ks-planted", "team-a/ks-web"}, childNames(got),
		"without an inventory, its own and target namespaces only")
}

func item(apiVersion, kind, ns, name string) unstructured.Unstructured {
	u := unstructured.Unstructured{Object: map[string]interface{}{}}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

// A cluster-scoped child has no namespace to match; it already carries the parent's labels,
// which only someone able to create cluster-scoped objects can set on it.
func TestFluxKeepsClusterScopedChildren(t *testing.T) {
	hr := fluxParent(t, "helm.toolkit.fluxcd.io/v2", "HelmRelease", map[string]interface{}{})
	managed := fluxManaged(hr)
	require.True(t, managed(item("rbac.authorization.k8s.io/v1", "ClusterRole", "", "shop-reader")))
	require.False(t, managed(item("apps/v1", "Deployment", "team-b", "web")))
}

// Flux writes RBAC names in inventory IDs with ':' escaped as '__'.
func TestFluxInventoryMatchesEscapedRBACNames(t *testing.T) {
	ks := fluxParent(t, "kustomize.toolkit.fluxcd.io/v1", "Kustomization", map[string]interface{}{
		"status": map[string]interface{}{"inventory": map[string]interface{}{"entries": []interface{}{
			map[string]interface{}{"id": "team-a_system__shop_rbac.authorization.k8s.io_Role", "v": "v1"},
		}}},
	})
	managed := fluxManaged(ks)
	require.True(t, managed(item("rbac.authorization.k8s.io/v1", "Role", "team-a", "system:shop")))
	require.False(t, managed(item("rbac.authorization.k8s.io/v1", "Role", "team-a", "system:other")))
}

// With --legacy-flux-tree-labels=audit, every object carrying a HelmRelease's or Kustomization's
// labels is still its child, and each one it does not manage is reported; on keeps them silently.
func TestFluxChildrenKeepEveryLabelledObjectInAuditAndOn(t *testing.T) {
	prev := query.LegacyFluxTreeLabels
	t.Cleanup(func() { query.LegacyFluxTreeLabels = prev })
	query.LegacyFluxTreeLabels = legacy.Audit
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	hrLabels := map[string]string{"helm.toolkit.fluxcd.io/name": "shop", "helm.toolkit.fluxcd.io/namespace": "team-a"}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		fluxLabelled("team-a", "web", hrLabels), fluxLabelled("other", "aaa-labelled", hrLabels),
	).Build()
	app := legacytest.Application("team-a", "shop")
	ctx, rec := legacytest.WithApplication(context.Background(), app)
	hr := fluxParent(t, "helm.toolkit.fluxcd.io/v2", "HelmRelease", map[string]interface{}{})
	before := testutil.ToFloat64(legacy.Uses.WithLabelValues(query.FlagFluxTreeLabels))
	got, err := listItemByRule(ctx, cli, ResourceType{APIVersion: "apps/v1", Kind: "Deployment"}, hr, nil, helmRelease2AnyListOption, true)
	require.NoError(t, err)
	require.Equal(t, []string{"other/aaa-labelled", "team-a/web"}, childNames(got), "the old children")
	require.Equal(t, before+1, testutil.ToFloat64(legacy.Uses.WithLabelValues(query.FlagFluxTreeLabels)), "the one it does not manage is counted")
	require.Len(t, rec.On(app), 1)
	require.Contains(t, rec.On(app)[0], "other/aaa-labelled")
	require.Contains(t, rec.On(app)[0], "--legacy-flux-tree-labels=audit")

	query.LegacyFluxTreeLabels = legacy.On
	got, err = listItemByRule(ctx, cli, ResourceType{APIVersion: "apps/v1", Kind: "Deployment"}, hr, nil, helmRelease2AnyListOption, true)
	require.NoError(t, err)
	require.Equal(t, []string{"other/aaa-labelled", "team-a/web"}, childNames(got), "on keeps the old children too")
	require.Equal(t, before+1, testutil.ToFloat64(legacy.Uses.WithLabelValues(query.FlagFluxTreeLabels)), "silently")
	require.Len(t, rec.On(app), 1)
}
