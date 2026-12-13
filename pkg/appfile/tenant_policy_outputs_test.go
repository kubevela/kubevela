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

// renderPolicyIn renders, for an Application in team-a, the default-scope policy of type
// "pol" defined in defNamespace with the given output.
func renderPolicyIn(t *testing.T, defNamespace, output string) error {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	def := &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "pol", Namespace: defNamespace},
		Spec:       v1beta1.PolicyDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: output + "\nparameter: {}\n"}}},
	}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(mapper).WithObjects(def,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationWritableFrom: "team-a"}}},
	).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(func() { singleton.KubeClient.Reload() })
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{
			Components: []oamcommon.ApplicationComponent{},
			Policies:   []v1beta1.AppPolicy{{Name: "p", Type: "pol", Properties: &runtime.RawExtension{Raw: []byte(`{}`)}}},
		},
	}
	af, err := NewApplicationParser(cli).GenerateAppFile(util.SetNamespaceInCtx(context.Background(), "team-a"), app)
	require.NoError(t, err)
	require.Len(t, af.ParsedPolicies, 1)
	_, err = af.generatePolicyUnstructured(af.ParsedPolicies[0], nil)
	return err
}

// A default-scope policy's outputs are dispatched for the Application like a component's, so a
// policy installed outside the system namespace follows the tenant write rule too.
func TestTenantPolicyOutputsFollowTheTenantRule(t *testing.T) {
	cm := func(ns string) string {
		meta := `name: "cm"`
		if ns != "" {
			meta += `, namespace: "` + ns + `"`
		}
		return `output: {apiVersion: "v1", kind: "ConfigMap", metadata: {` + meta + `}}`
	}
	require.NoError(t, renderPolicyIn(t, "team-a", cm("")), "the Application's namespace")
	require.NoError(t, renderPolicyIn(t, "team-a", cm("shared")), "a namespace that grants write access")
	require.ErrorContains(t, renderPolicyIn(t, "team-a", cm("team-b")), "writable-from")
	require.ErrorContains(t, renderPolicyIn(t, "team-a",
		`output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "cm"}
outputs: extra: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "team-b"}}`), "writable-from", "every output")
	require.NoError(t, renderPolicyIn(t, "vela-system", cm("team-b")), "a platform policy keeps today's behaviour")
}
