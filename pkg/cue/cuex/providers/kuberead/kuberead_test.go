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

package kuberead

import (
	"context"
	"testing"

	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

func TestDefaultPackageUnscopedCalls(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "vela-system"}}).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(singleton.KubeClient.Reload)

	cm := func() *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("v1")
		u.SetKind("ConfigMap")
		u.SetNamespace("vela-system")
		u.SetName("c")
		return u
	}
	get := func() error {
		_, err := getIfScoped(context.Background(), &kube.ResourceParams{Params: kube.ResourceVars{Resource: cm()}})
		return err
	}
	list := func() error {
		_, err := listIfScoped(context.Background(), &kube.ListParams{Params: kube.ListVars{Resource: cm()}})
		return err
	}
	apply := func() error {
		_, err := applyIfScoped(context.Background(), &kube.ResourceParams{Params: kube.ResourceVars{Resource: cm()}})
		return err
	}
	patch := func() error {
		_, err := patchIfScoped(context.Background(), &kube.PatchParams{Params: kube.PatchVars{Resource: cm()}})
		return err
	}

	// Outside vela-core (CUE conversion, the CLI's VelaQL views) an unscoped
	// call runs as before.
	renderscope.SetScopeRequired(false)
	require.NoError(t, get())
	require.NoError(t, list())

	// In vela-core it is refused, writes included.
	renderscope.SetScopeRequired(true)
	t.Cleanup(func() { renderscope.SetScopeRequired(false) })
	for name, call := range map[string]func() error{"get": get, "list": list, "apply": apply, "patch": patch} {
		require.ErrorContains(t, call(), "outside an Application render is not allowed in vela-core", name)
	}
	require.ErrorContains(t, get(), "ConfigMap vela-system/c")
}

// A scoped apply or patch is a definition's write: a tenant-tier definition's goes through the
// tenant write rule, not only the check that a scope exists.
func TestDefaultPackageScopedWritesAreChecked(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}}).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(singleton.KubeClient.Reload)
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	cm := func(ns string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("v1")
		u.SetKind("ConfigMap")
		u.SetNamespace(ns)
		u.SetName("c")
		return u
	}
	tenant := renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
		renderscope.DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	_, err := applyIfScoped(tenant, &kube.ResourceParams{Params: kube.ResourceVars{Resource: cm("vela-system")}})
	require.ErrorContains(t, err, "writable-from")
	_, err = patchIfScoped(tenant, &kube.PatchParams{Params: kube.PatchVars{Resource: cm("vela-system")}})
	require.ErrorContains(t, err, "writable-from")
	_, err = applyIfScoped(tenant, &kube.ResourceParams{Params: kube.ResourceVars{Resource: cm("team-a")}})
	require.NoError(t, err, "its own namespace")
}

// twoClusters serves a hub and a managed cluster from two clients, each holding a ConfigMap
// "settings" whose team names the cluster it is on, and returns the clusters the managed
// cluster's client was asked for (multicluster.ClusterFrom of each call's context).
func twoClusters(t *testing.T) *[]string {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	settings := func(ns, team string) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: ns}, Data: map[string]string{"team": team}}
	}
	hub := fake.NewClientBuilder().WithScheme(scheme).WithObjects(settings("team-a", "hub-team-a"), settings("service-x", "hub-team-a")).Build()
	asked := &[]string{}
	record := func(ctx context.Context) {
		cluster, _ := pkgmulticluster.ClusterFrom(ctx)
		*asked = append(*asked, cluster)
	}
	spoke := interceptor.NewClient(fake.NewClientBuilder().WithScheme(scheme).WithObjects(settings("service-x", "spoke-team-a")).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			record(ctx)
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			record(ctx)
			return c.List(ctx, list, opts...)
		},
	})
	singleton.KubeClient.Set(hub)
	t.Cleanup(singleton.KubeClient.Reload)
	prevCluster := ClusterClient
	ClusterClient = singleton.NewSingleton(func() client.Client { return spoke })
	t.Cleanup(func() { ClusterClient = prevCluster })
	return asked
}

// placedOnSpoke is the scope of a render for an Application in team-a whose topology places it
// in service-x on spoke-1.
func placedOnSpoke() context.Context {
	return renderscope.WithPlacements(renderscope.WithAppNamespace(context.Background(), "team-a"),
		map[string][]string{"spoke-1": {"service-x"}})
}

func settingsOn(cluster, ns string) *kube.ResourceParams {
	cm := configMap()
	cm.SetName("settings")
	cm.SetNamespace(ns)
	return &kube.ResourceParams{Params: kube.ResourceVars{Cluster: cluster, Resource: cm}}
}

// A read that names a managed cluster is answered by that cluster, not the hub: the cluster
// reaches the client that routes through cluster-gateway, in the call's context. A read of the
// hub stays on the hub's client.
func TestReadsReachTheClusterTheyName(t *testing.T) {
	asked := twoClusters(t)
	ctx := placedOnSpoke()

	for name, get := range map[string]func(context.Context, *kube.ResourceParams) (*kube.ResourceReturns, error){
		"workload": Get, "default": getIfScoped, "platform": GetOnCluster,
	} {
		*asked = nil
		ret, err := get(ctx, settingsOn("spoke-1", "service-x"))
		require.NoError(t, err, name)
		assert.Equal(t, "spoke-team-a", ret.Returns.Object["data"].(map[string]interface{})["team"], name)
		assert.Equal(t, []string{"spoke-1"}, *asked, name)

		*asked = nil
		for _, cluster := range []string{"", "local"} {
			ret, err = get(ctx, settingsOn(cluster, "team-a"))
			require.NoError(t, err, name)
			assert.Equal(t, "hub-team-a", ret.Returns.Object["data"].(map[string]interface{})["team"], name)
		}
		assert.Empty(t, *asked, "%s: a hub read stays on the hub", name)
	}

	for name, list := range map[string]func(context.Context, *kube.ListParams) (*kube.ListReturns, error){
		"workload": List, "default": listIfScoped, "platform": ListOnCluster,
	} {
		*asked = nil
		p := &kube.ListParams{Params: kube.ListVars{Cluster: "spoke-1", Resource: configMap(), Filter: &kube.ListFilter{Namespace: "service-x"}}}
		ret, err := list(ctx, p)
		require.NoError(t, err, name)
		require.Len(t, ret.Returns.Items, 1, name)
		assert.Equal(t, "spoke-team-a", ret.Returns.Items[0].Object["data"].(map[string]interface{})["team"], name)
		assert.Equal(t, []string{"spoke-1"}, *asked, name)
	}
}

// The read rule still holds for a managed cluster, and is decided for the cluster the read
// names: only the namespaces the topology places the Application into there, and a refused
// read never reaches the cluster.
func TestReadsOfAManagedClusterAreConfined(t *testing.T) {
	asked := twoClusters(t)
	ctx := placedOnSpoke()

	_, err := Get(ctx, settingsOn("spoke-1", "team-a"))
	require.ErrorContains(t, err, "on another cluster only the namespaces the Application's topology places it into there")
	_, err = Get(ctx, settingsOn("spoke-2", "service-x"))
	require.ErrorContains(t, err, "on cluster spoke-2")
	_, err = List(ctx, &kube.ListParams{Params: kube.ListVars{Cluster: "spoke-1", Resource: configMap(), Filter: &kube.ListFilter{Namespace: "kube-system"}}})
	require.ErrorContains(t, err, "kube-* namespaces are reserved")
	assert.Empty(t, *asked, "a refused read never reaches the cluster")
}

func configMap() *unstructured.Unstructured {
	cm := &unstructured.Unstructured{}
	cm.SetAPIVersion("v1")
	cm.SetKind("ConfigMap")
	return cm
}
