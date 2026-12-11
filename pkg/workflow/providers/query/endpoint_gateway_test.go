/*
 Copyright 2026. The KubeVela Authors.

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
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gatewayv1beta1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	querytypes "github.com/oam-dev/kubevela/pkg/utils/types"
)

// gatewayGetCounter wraps a fake client and counts the Gets it serves for Gateways.
func gatewayGetCounter(t *testing.T, objs ...client.Object) (client.Client, *int) {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, gatewayv1beta1.AddToScheme(s))
	gets := 0
	cli := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*gatewayv1beta1.Gateway); ok {
				gets++
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	return cli, &gets
}

// maximalRoute builds an HTTPRoute with the API's maximum 16 rules, 16 hostnames and 32
// parentRefs, each parentRef naming a Gateway from gatewayName.
func maximalRoute(name string, gatewayName func(i int) string) gatewayv1beta1.HTTPRoute {
	kind := gatewayv1beta1.Kind("Gateway")
	prefix := gatewayv1beta1.PathMatchPathPrefix
	route := gatewayv1beta1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}}
	for i := 0; i < 32; i++ {
		route.Spec.ParentRefs = append(route.Spec.ParentRefs, gatewayv1beta1.ParentReference{Kind: &kind, Name: gatewayv1beta1.ObjectName(gatewayName(i))})
	}
	for i := 0; i < 16; i++ {
		route.Spec.Hostnames = append(route.Spec.Hostnames, gatewayv1beta1.Hostname(fmt.Sprintf("h%d.example.com", i)))
		route.Spec.Rules = append(route.Spec.Rules, gatewayv1beta1.HTTPRouteRule{Matches: []gatewayv1beta1.HTTPRouteMatch{{
			Path: &gatewayv1beta1.HTTPPathMatch{Type: &prefix, Value: ptr.To(fmt.Sprintf("/p%d", i))},
		}}})
	}
	return route
}

// Deriving endpoints for one route reads each distinct, unresolvable Gateway once, not once per
// rule and hostname: the lookup's inputs do not change between iterations.
func TestHTTPRouteReadsEachGatewayOnce(t *testing.T) {
	cli, gets := gatewayGetCounter(t)
	route := maximalRoute("web", func(i int) string { return fmt.Sprintf("missing-%d", i) })
	got := generatorFromHTTPRoute(context.Background(), cli, route, "", "web")
	require.Len(t, got, 16)
	require.Equal(t, 32, *gets, "want one Gateway read per distinct parentRef")
	require.Equal(t, querytypes.HTTP, *got[0].Endpoint.AppProtocol)
	require.Equal(t, 80, got[0].Endpoint.Port)
}

// A parentRef repeated within a route, or shared by several routes in one collection, is read once.
// CollectServiceEndpoints wraps its client with withGatewayReadCache once per collection, as here.
func TestServiceEndpointsReadEachGatewayOncePerCollection(t *testing.T) {
	gw := &gatewayv1beta1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "default"},
		Spec: gatewayv1beta1.GatewaySpec{Listeners: []gatewayv1beta1.Listener{{
			Name: "https", Port: 443, Protocol: gatewayv1beta1.HTTPSProtocolType,
		}}},
	}
	// Each route names "missing" (unresolvable) before "gw", 16 times each.
	ref := func(i int) string {
		if i < 16 {
			return "missing"
		}
		return "gw"
	}
	cli, gets := gatewayGetCounter(t, gw)
	collection := withGatewayReadCache(cli)
	var got []querytypes.ServiceEndpoint
	for _, name := range []string{"r1", "r2"} {
		got = append(got, generatorFromHTTPRoute(context.Background(), collection, maximalRoute(name, ref), "", "web")...)
	}
	require.Len(t, got, 32)
	require.Equal(t, 2, *gets, "want one read each of Gateway missing and gw per collection")
	for _, ep := range got {
		require.Equal(t, querytypes.HTTPS, *ep.Endpoint.AppProtocol)
		require.Equal(t, 443, ep.Endpoint.Port)
	}
}

// Two routes in one collection that share a Gateway but attach to different listeners
// (sectionName) each get their own listener's port and protocol: the cache keys on the Gateway,
// and the listener is chosen after the read, so the result equals an uncached collection.
func TestSharedGatewayDifferentSectionNamesMatchUncached(t *testing.T) {
	gw := &gatewayv1beta1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "default"},
		Spec: gatewayv1beta1.GatewaySpec{Listeners: []gatewayv1beta1.Listener{
			{Name: "http", Port: 80, Protocol: gatewayv1beta1.HTTPProtocolType},
			{Name: "https", Port: 443, Protocol: gatewayv1beta1.HTTPSProtocolType},
		}},
	}
	kind := gatewayv1beta1.Kind("Gateway")
	prefix := gatewayv1beta1.PathMatchPathPrefix
	route := func(name, section string) gatewayv1beta1.HTTPRoute {
		s := gatewayv1beta1.SectionName(section)
		return gatewayv1beta1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: gatewayv1beta1.HTTPRouteSpec{
				CommonRouteSpec: gatewayv1beta1.CommonRouteSpec{ParentRefs: []gatewayv1beta1.ParentReference{{Kind: &kind, Name: "gw", SectionName: &s}}},
				Hostnames:       []gatewayv1beta1.Hostname{"example.com"},
				Rules: []gatewayv1beta1.HTTPRouteRule{{Matches: []gatewayv1beta1.HTTPRouteMatch{{
					Path: &gatewayv1beta1.HTTPPathMatch{Type: &prefix, Value: ptr.To("/" + name)},
				}}}},
			},
		}
	}
	routes := []gatewayv1beta1.HTTPRoute{route("plain", "http"), route("secure", "https")}

	base, _ := gatewayGetCounter(t, gw)
	var want []querytypes.ServiceEndpoint
	for _, r := range routes {
		want = append(want, generatorFromHTTPRoute(context.Background(), base, r, "", "web")...)
	}

	raw, gets := gatewayGetCounter(t, gw)
	cached := withGatewayReadCache(raw)
	var got []querytypes.ServiceEndpoint
	for _, r := range routes {
		got = append(got, generatorFromHTTPRoute(context.Background(), cached, r, "", "web")...)
	}
	require.Equal(t, want, got)
	require.Equal(t, 1, *gets)
	require.Equal(t, querytypes.HTTP, *got[0].Endpoint.AppProtocol)
	require.Equal(t, 80, got[0].Endpoint.Port)
	require.Equal(t, querytypes.HTTPS, *got[1].Endpoint.AppProtocol)
	require.Equal(t, 443, got[1].Endpoint.Port)
}

// Endpoints are made per rule and hostname, so a route without hostnames has none and reads no
// Gateway.
func TestHTTPRouteWithoutHostnamesReadsNoGateway(t *testing.T) {
	cli, gets := gatewayGetCounter(t)
	route := maximalRoute("web", func(i int) string { return fmt.Sprintf("missing-%d", i) })
	route.Spec.Hostnames = nil
	require.Empty(t, generatorFromHTTPRoute(context.Background(), cli, route, "", "web"))
	require.Zero(t, *gets)
}
