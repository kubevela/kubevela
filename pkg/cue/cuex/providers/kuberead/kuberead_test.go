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
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// listCall is what one List asked the client for.
type listCall struct {
	limit    int64
	cont     string
	returned int
}

// withConfigMaps serves n ConfigMaps in "ns", each with a value of size bytes, through a client
// that pages a list as the API server does (the fake client ignores Limit and Continue), and
// returns the List calls it served.
func withConfigMaps(t *testing.T, n, size int) *[]listCall {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	objs := make([]client.Object, 0, n)
	for i := 0; i < n; i++ {
		objs = append(objs, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("cm-%d", i), Namespace: "ns", Labels: map[string]string{"app": "x"}},
			Data:       map[string]string{"v": strings.Repeat("v", size)},
		})
	}
	calls := &[]listCall{}
	paging := interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			lo := (&client.ListOptions{}).ApplyOptions(opts)
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			ul := list.(*unstructured.UnstructuredList)
			from := 0
			if lo.Continue != "" {
				var err error
				if from, err = strconv.Atoi(lo.Continue); err != nil {
					return err
				}
			}
			to := len(ul.Items)
			if lo.Limit > 0 && from+int(lo.Limit) < to {
				to = from + int(lo.Limit)
			}
			ul.Items = ul.Items[from:to]
			ul.SetContinue("")
			if to < len(objs) {
				ul.SetContinue(strconv.Itoa(to))
			}
			*calls = append(*calls, listCall{limit: lo.Limit, cont: lo.Continue, returned: len(ul.Items)})
			return nil
		},
	}
	prev := singleton.KubeClient.Get()
	singleton.KubeClient.Set(interceptor.NewClient(fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build(), paging))
	t.Cleanup(func() { singleton.KubeClient.Set(prev) })
	return calls
}

func configMap() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("ConfigMap")
	return u
}

func listParams() *kube.ListParams {
	return &kube.ListParams{Params: kube.ListVars{Resource: configMap(), Filter: &kube.ListFilter{Namespace: "ns"}}}
}

// recording is a context whose Reserver records what it is asked for, and refuses past limit.
func recording(limit int64) (context.Context, *int64) {
	var got int64
	return readbudget.WithReserver(context.Background(), func(_ context.Context, n int64) error {
		got += n
		if got > limit {
			return errors.New("no room")
		}
		return nil
	}), &got
}

// A list larger than the bound is refused rather than read whole or cut short.
func TestListIsBoundedInObjects(t *testing.T) {
	prev := maxListItems
	maxListItems = 3
	t.Cleanup(func() { maxListItems = prev })

	withConfigMaps(t, 3, 10)
	ret, err := boundedList(context.Background(), listParams())
	require.NoError(t, err)
	assert.Len(t, ret.Returns.Items, 3, "a list at the bound is whole")

	withConfigMaps(t, 4, 10)
	_, err = boundedList(context.Background(), listParams())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "more than 3 objects")
	assert.Contains(t, err.Error(), "filter.matchingLabels")
}

// A list is bounded in bytes by what an HTTP response may hold.
func TestListIsBoundedInBytes(t *testing.T) {
	prev := httpguard.MaxResponseBytes
	httpguard.MaxResponseBytes = 8 << 10
	t.Cleanup(func() { httpguard.MaxResponseBytes = prev })

	withConfigMaps(t, 3, 2<<10)
	_, err := boundedList(context.Background(), listParams())
	require.NoError(t, err)

	withConfigMaps(t, 5, 2<<10)
	_, err = boundedList(context.Background(), listParams())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--max-workflow-http-response-bytes")
}

// What #Get and #List read is reserved before CUE is handed it, and a refusal is returned in
// place of the objects.
func TestReadsAreReserved(t *testing.T) {
	withConfigMaps(t, 4, 1<<10)

	ctx, got := recording(1 << 20)
	_, err := boundedList(ctx, listParams())
	require.NoError(t, err)
	assert.Greater(t, *got, int64(4<<10), "the list is charged at about its JSON size")
	assert.Less(t, *got, int64(8<<10))

	ctx, got = recording(1 << 20)
	cm := configMap()
	cm.SetName("cm-0")
	cm.SetNamespace("ns")
	_, err = boundedGet(ctx, &kube.ResourceParams{Params: kube.ResourceVars{Resource: cm}})
	require.NoError(t, err)
	assert.Greater(t, *got, int64(1<<10), "the object is charged at about its JSON size")

	ctx, _ = recording(100)
	_, err = boundedList(ctx, listParams())
	require.EqualError(t, err, "no room")
	cm = configMap()
	cm.SetName("cm-0")
	cm.SetNamespace("ns")
	_, err = boundedGet(ctx, &kube.ResourceParams{Params: kube.ResourceVars{Resource: cm}})
	require.EqualError(t, err, "no room")
}

// The bounds reach the reads themselves: a list is asked for in pages of listPageSize, never
// for more than one object past maxListItems in all, and the read stops at the first page past
// a bound, so a list of many objects is not read whole before it is refused.
func TestListReadsInBoundedPages(t *testing.T) {
	prevItems, prevPage := maxListItems, listPageSize
	maxListItems, listPageSize = 10, 4
	t.Cleanup(func() { maxListItems, listPageSize = prevItems, prevPage })

	// a list at the bound is read in pages, the last asked for one past what is left
	calls := withConfigMaps(t, 10, 10)
	ret, err := boundedList(context.Background(), listParams())
	require.NoError(t, err)
	assert.Len(t, ret.Returns.Items, 10)
	assert.Empty(t, ret.Returns.GetContinue())
	assert.Equal(t, []listCall{{4, "", 4}, {4, "4", 4}, {3, "8", 2}}, *calls)

	// a longer one stops at the first object past the bound, whatever is left
	calls = withConfigMaps(t, 1000, 10)
	_, err = boundedList(context.Background(), listParams())
	require.ErrorContains(t, err, "more than 10 objects")
	assert.Equal(t, []listCall{{4, "", 4}, {4, "4", 4}, {3, "8", 3}}, *calls)

	// a list past the byte bound stops at the first page that crosses it
	prevBytes := httpguard.MaxResponseBytes
	httpguard.MaxResponseBytes = 6 << 10
	t.Cleanup(func() { httpguard.MaxResponseBytes = prevBytes })
	calls = withConfigMaps(t, 10, 1<<10)
	_, err = boundedList(context.Background(), listParams())
	require.ErrorContains(t, err, "--max-workflow-http-response-bytes")
	assert.Equal(t, []listCall{{4, "", 4}, {4, "4", 4}}, *calls, "the third page is never read")
}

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
	prevHub := singleton.KubeClient.Get()
	singleton.KubeClient.Set(hub)
	prevCluster := ClusterClient
	ClusterClient = singleton.NewSingleton(func() client.Client { return spoke })
	t.Cleanup(func() {
		singleton.KubeClient.Set(prevHub)
		ClusterClient = prevCluster
	})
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
		"source": Get, "workload": workloadGet, "default": getIfScoped, "platform": GetOnCluster,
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
		"source": List, "workload": workloadList, "default": listIfScoped, "platform": ListOnCluster,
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
	require.Error(t, err)
	assert.Empty(t, *asked, "a refused read never reaches the cluster")
}
