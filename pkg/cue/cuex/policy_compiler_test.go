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

package cuex

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// TestWorkloadCompilerPackageSetIsDeliberate pins what component, trait and
// default-scope policy templates can import: no http, config or kube writes.
func TestWorkloadCompilerPackageSetIsDeliberate(t *testing.T) {
	var names []string
	for _, p := range WorkloadPackages() {
		names = append(names, p.GetName())
	}
	require.ElementsMatch(t, []string{"helm", "base64", "cue", "util", "kube"}, names)
}

func TestPlatformPolicyPackageSetIsDeliberate(t *testing.T) {
	names := func(ps []interface{ GetName() string }) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.GetName())
		}
		return out
	}
	var platform, tenant []interface{ GetName() string }
	for _, p := range PlatformPolicyPackages() {
		platform = append(platform, p)
	}
	for _, p := range TenantPolicyPackages() {
		tenant = append(tenant, p)
	}
	require.ElementsMatch(t, []string{"helm", "base64", "cue", "util", "kube", "http"}, names(platform))
	require.ElementsMatch(t, []string{"helm", "base64", "cue", "util", "kube"}, names(tenant),
		"no network for policies outside the system definition namespace")
}

// An Application-scoped policy in vela-system reads what the platform needs;
// one installed anywhere else reads its Application's namespace, and other
// namespaces only where they grant it, without any legacy flag.
func TestApplicationPolicyReads(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationReadableFrom: "team-a"}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "platform-config", Namespace: "vela-system"}, Data: map[string]string{"v": "platform"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "platform-config", Namespace: "team-a"}, Data: map[string]string{"v": "mine"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "platform-config", Namespace: "shared"}, Data: map[string]string{"v": "shared"}},
	).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(func() { singleton.KubeClient.Reload() })
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	read := func(policyNs, ns string) (string, error) {
		ctx := renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
			renderscope.DefinitionRef{Kind: "PolicyDefinition", Name: "p", Namespace: policyNs})
		v, err := ApplicationPolicyCompilerFor(ctx, policyNs).CompileString(ctx, `import "vela/kube"
_c: kube.#Get & {$params: resource: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "platform-config", namespace: "`+ns+`"}}}
out: _c.$returns.data.v
`)
		if err != nil {
			return "", err
		}
		return v.LookupPath(cue.ParsePath("out")).String()
	}
	got, err := read("vela-system", "vela-system")
	require.NoError(t, err)
	require.Equal(t, "platform", got, "a vela-system policy reads vela-system")

	got, err = read("team-a", "team-a")
	require.NoError(t, err)
	require.Equal(t, "mine", got, "a tenant policy reads its Application's namespace, with no legacy flag")
	got, err = read("team-a", "shared")
	require.NoError(t, err)
	require.Equal(t, "shared", got, "and a namespace that grants it")
	_, err = read("team-a", "vela-system")
	require.ErrorContains(t, err, renderscope.AnnotationReadableFrom, "but nowhere else")
}
