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
	"testing"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

const clusterRoleOutput = `output: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole", metadata: name: "team-reader"}`

// scopeTestClient is a cluster holding defs whose REST mapping knows
// ClusterRole as cluster-scoped when mapClusterRole is set, and knows nothing
// otherwise, as a client whose cluster cannot be reached.
func scopeTestClient(mapClusterRole bool, defs ...client.Object) client.Client {
	mapper := meta.NewDefaultRESTMapper(nil)
	if mapClusterRole {
		mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
		mapper.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}, meta.RESTScopeRoot)
	}
	objs := append([]client.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}}}, defs...)
	return fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(mapper).WithObjects(objs...).Build()
}

// withSingleton makes the process-wide client c for the test.
func withSingleton(t *testing.T, c client.Client) {
	t.Helper()
	singleton.KubeClient.Set(c)
	t.Cleanup(func() { singleton.KubeClient.Reload() })
}

// appfileFor parses app, for team-a, with cli as the caller's client.
func appfileFor(t *testing.T, cli client.Client, app *v1beta1.Application) *Appfile {
	t.Helper()
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })
	af, err := NewApplicationParser(cli).GenerateAppFile(util.SetNamespaceInCtx(context.Background(), "team-a"), app)
	require.NoError(t, err)
	return af
}

func tenantPolicyApp() *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{
			Components: []oamcommon.ApplicationComponent{},
			Policies:   []v1beta1.AppPolicy{{Name: "p", Type: "pol", Properties: &runtime.RawExtension{Raw: []byte(`{}`)}}},
		},
	}
}

func tenantPolicyDef(output string) *v1beta1.PolicyDefinition {
	return &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "pol", Namespace: "team-a"},
		Spec:       v1beta1.PolicyDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: output + "\nparameter: {}\n"}}},
	}
}

// The tenant write check asks the caller's client whether an object is
// namespaced, not the process-wide one: in vela mcp and the CLI that one is
// built from the ambient kubeconfig, which may name another cluster or none.
func TestTenantScopeCheckUsesTheCallersClient(t *testing.T) {
	for name, ambient := range map[string]client.Client{
		"no process-wide client":          nil,
		"an unreachable process-wide one": scopeTestClient(false),
	} {
		t.Run(name, func(t *testing.T) {
			t.Run("policy", func(t *testing.T) {
				cli := scopeTestClient(true, tenantPolicyDef(clusterRoleOutput))
				withSingleton(t, ambient)
				af := appfileFor(t, cli, tenantPolicyApp())
				require.Len(t, af.ParsedPolicies, 1)
				_, err := af.RenderPolicy(af.ParsedPolicies[0])
				require.ErrorContains(t, err, "cluster-scoped objects are outside every namespace")
				_, err = af.GeneratePolicyManifests(context.Background(), cli)
				require.ErrorContains(t, err, "cluster-scoped objects are outside every namespace")
				// the client GeneratePolicyManifests is given is used when the
				// Appfile carries none
				af.KubeClient = nil
				_, err = af.GeneratePolicyManifests(context.Background(), cli)
				require.ErrorContains(t, err, "cluster-scoped objects are outside every namespace")
			})
			t.Run("component", func(t *testing.T) {
				cli := scopeTestClient(true, tenantCompDef("c", "team-a", clusterRoleOutput))
				withSingleton(t, ambient)
				af := appfileFor(t, cli, &v1beta1.Application{
					ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"},
					Spec:       v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{{Name: "web", Type: "c"}}},
				})
				_, err := af.GenerateComponentManifests()
				require.ErrorContains(t, err, "cluster-scoped objects are outside every namespace")
			})
			t.Run("a namespaced object still renders", func(t *testing.T) {
				cli := scopeTestClient(true, tenantPolicyDef(`output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "cm"}`))
				withSingleton(t, ambient)
				af := appfileFor(t, cli, tenantPolicyApp())
				r, err := af.RenderPolicy(af.ParsedPolicies[0])
				require.NoError(t, err)
				require.Equal(t, "team-a", r.Output.GetNamespace(), "the Application's namespace is still stamped on it")
			})
		})
	}
}

// When no client can tell whether a policy's object is namespaced, the
// namespace RenderPolicy stamps on it does not make it look namespaced: an
// object the template left without a namespace is refused, not allowed.
func TestATenantPolicyObjectOfUnknownScopeIsRefused(t *testing.T) {
	cli := scopeTestClient(false, tenantPolicyDef(clusterRoleOutput))
	withSingleton(t, nil)
	af := appfileFor(t, cli, tenantPolicyApp())
	_, err := af.RenderPolicy(af.ParsedPolicies[0])
	require.ErrorContains(t, err, "cannot tell whether ClusterRole")
	require.ErrorContains(t, err, "--legacy-cluster-scoped-writes")

	// a template that names the namespace keeps the namespace rule
	cli = scopeTestClient(false, tenantPolicyDef(`output: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: {name: "r", namespace: "team-a"}}`))
	af = appfileFor(t, cli, tenantPolicyApp())
	_, err = af.RenderPolicy(af.ParsedPolicies[0])
	require.NoError(t, err)
}
