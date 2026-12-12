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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// gatewayCall is one request the fake cluster-gateway served for a managed cluster.
type gatewayCall struct {
	cluster string
	path    string
	user    string
	groups  []string
}

// fakeGateway is an API server that also answers cluster-gateway's proxy paths
// (/apis/cluster.core.oam.dev/v1alpha1/clustergateways/<cluster>/proxy/...), serving
// discovery for v1 and one ConfigMap service-x/settings on every cluster. It records the
// proxied requests that are not discovery.
func fakeGateway(t *testing.T) (*httptest.Server, func() []gatewayCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []gatewayCall
	const proxy = "/apis/cluster.core.oam.dev/v1alpha1/clustergateways/"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, cluster := r.URL.Path, ""
		if rest, ok := strings.CutPrefix(path, proxy); ok {
			parts := strings.SplitN(rest, "/", 3)
			if len(parts) < 2 || parts[1] != "proxy" {
				// FailNow may only run on the test goroutine.
				t.Errorf("not a proxy path: %s", path)
				http.Error(w, "not a proxy path", http.StatusBadRequest)
				return
			}
			cluster = parts[0]
			path = "/"
			if len(parts) == 3 {
				path += parts[2]
			}
		}
		w.Header().Set("Content-Type", "application/json")
		var body interface{}
		switch path {
		case "/api":
			body = &metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}}
		case "/apis":
			body = &metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}}
		case "/api/v1":
			body = &metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList"}, GroupVersion: "v1", APIResources: []metav1.APIResource{
				{Name: "configmaps", Namespaced: true, Kind: "ConfigMap", Verbs: metav1.Verbs{"get", "list"}},
			}}
		case "/api/v1/namespaces/service-x/configmaps/settings", "/api/v1/namespaces/service-x/configmaps":
			mu.Lock()
			calls = append(calls, gatewayCall{cluster: cluster, path: r.URL.Path, user: r.Header.Get("Impersonate-User"), groups: r.Header.Values("Impersonate-Group")})
			mu.Unlock()
			cm := map[string]interface{}{
				"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]interface{}{"name": "settings", "namespace": "service-x"},
				"data":     map[string]interface{}{"team": "team-on-" + cluster},
			}
			body = cm
			if strings.HasSuffix(path, "/configmaps") {
				body = map[string]interface{}{"apiVersion": "v1", "kind": "ConfigMapList", "metadata": map[string]interface{}{}, "items": []interface{}{cm}}
			}
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode the response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []gatewayCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]gatewayCall(nil), calls...)
	}
}

// useGateway points ClusterClient at a client built the way vela-core builds it, on a hub
// config whose API server is srv, with --cluster-gateway-url srv.
func useGateway(t *testing.T, srv *httptest.Server, disableRemoteClusterClient bool) {
	t.Helper()
	cli, err := newGatewayClient(&rest.Config{Host: srv.URL}, pkgmulticluster.ClusterGatewayClientOptions{URL: srv.URL}, disableRemoteClusterClient)
	require.NoError(t, err)
	prev := ClusterClient
	ClusterClient = singleton.NewSingleton(func() client.Client { return cli })
	t.Cleanup(func() { ClusterClient = prev })
}

// A read of a managed cluster reaches it through cluster-gateway as the user the render acts
// as, the way the controller dispatches there. Under authentication cluster-gateway runs with
// ClientIdentityPenetration, so a read sent as the controller's own ServiceAccount reaches the
// managed cluster as an identity it grants nothing, and is refused.
func TestManagedClusterReadsGoThroughTheGatewayAsTheRenderUser(t *testing.T) {
	for _, disableRemote := range []bool{false, true} {
		srv, calls := fakeGateway(t)
		useGateway(t, srv, disableRemote)

		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "team-a",
			Annotations: map[string]string{oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: "team-a"}}}
		for name, tc := range map[string]struct {
			ctx         context.Context
			user, group string
		}{
			"the render's user":          {request.WithUser(context.Background(), &user.DefaultInfo{Name: "alice", Groups: []string{"team-a"}}), "alice", "team-a"},
			"the Application's identity": {auth.WithApplicationIdentity(context.Background(), app), "alice", "team-a"},
			"the render's user, not the id": {request.WithUser(auth.WithApplicationIdentity(context.Background(), app),
				&user.DefaultInfo{Name: "bob", Groups: []string{"team-b"}}), "bob", "team-b"},
		} {
			ctx := tc.ctx
			before := len(calls())
			ret, err := GetOnCluster(ctx, settingsOn("spoke-1", "service-x"))
			require.NoError(t, err, name)
			assert.Equal(t, "team-on-spoke-1", ret.Returns.Object["data"].(map[string]interface{})["team"], name)
			got := calls()[before:]
			require.Len(t, got, 1, name)
			assert.Equal(t, "spoke-1", got[0].cluster, name)
			assert.Equal(t, "/apis/cluster.core.oam.dev/v1alpha1/clustergateways/spoke-1/proxy/api/v1/namespaces/service-x/configmaps/settings", got[0].path, name)
			assert.Equal(t, tc.user, got[0].user, "%s: impersonated (remote cluster client disabled: %v)", name, disableRemote)
			assert.Contains(t, got[0].groups, tc.group, name)
		}

		// Without a user (authentication off, no user annotation) it reads as the controller.
		before := len(calls())
		_, err := GetOnCluster(context.Background(), settingsOn("spoke-1", "service-x"))
		require.NoError(t, err)
		require.Len(t, calls()[before:], 1)
		assert.Empty(t, calls()[before].user)

		// A list goes the same way, bounded or not.
		for name, list := range map[string]func(context.Context, *kube.ListParams) (*kube.ListReturns, error){
			"unbounded": ListOnCluster, "bounded": boundedList,
		} {
			before = len(calls())
			ret, err := list(request.WithUser(context.Background(), &user.DefaultInfo{Name: "alice"}),
				&kube.ListParams{Params: kube.ListVars{Cluster: "spoke-1", Resource: configMap(), Filter: &kube.ListFilter{Namespace: "service-x"}}})
			require.NoError(t, err, name)
			require.Len(t, ret.Returns.Items, 1, name)
			got := calls()[before:]
			require.Len(t, got, 1, name)
			assert.Equal(t, "/apis/cluster.core.oam.dev/v1alpha1/clustergateways/spoke-1/proxy/api/v1/namespaces/service-x/configmaps", got[0].path, name)
			assert.Equal(t, "alice", got[0].user, name)
		}
	}
}
