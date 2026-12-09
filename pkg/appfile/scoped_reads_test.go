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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// readerComponent is a ComponentDefinition in namespace whose template reads
// field of the kind/ns/name object into its ConfigMap.
func readerComponent(namespace, kind, ns, name, field string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "reader", Namespace: namespace},
		Spec: v1beta1.ComponentDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: `
import "vela/kube"
_s: kube.#Get & {$params: resource: {apiVersion: "v1", kind: "` + kind + `", metadata: {name: "` + name + `", namespace: "` + ns + `"}}}
output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: context.name, data: v: "\(_s.$returns.data.` + field + `)"}
parameter: {}
`}}},
	}
}

func renderReader(t *testing.T, def *v1beta1.ComponentDefinition, extra ...client.Object) (string, error) {
	t.Helper()
	objs := append([]client.Object{def,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "platform-creds", Namespace: "vela-system"}, Data: map[string][]byte{"token": []byte("s3cr3t")}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "team-a"}, Data: map[string]string{"v": "mine"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "vela-system"}, Data: map[string]string{"v": "platform"}},
	}, extra...)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(func() { singleton.KubeClient.Reload() })
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"},
		Spec:       v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{{Name: "app", Type: "reader"}}},
	}
	ctx := util.SetNamespaceInCtx(context.Background(), "team-a")
	af, err := NewApplicationParser(cli).GenerateAppFile(ctx, app)
	require.NoError(t, err)
	comps, err := af.GenerateComponentManifests()
	if err != nil {
		return "", err
	}
	v, _ := comps[0].ComponentOutput.Object["data"].(map[string]interface{})["v"].(string)
	return v, nil
}

func TestTemplateReadsAreConfinedToTheApplicationNamespace(t *testing.T) {
	// vela-core installs the guarded default compiler at startup.
	velacuex.GuardDefaultCompiler()
	got, err := renderReader(t, readerComponent("vela-system", "ConfigMap", "team-a", "settings", "v"))
	require.NoError(t, err)
	require.Equal(t, "mine", got, "own namespace")

	_, err = renderReader(t, readerComponent("vela-system", "Secret", "vela-system", "platform-creds", "token"))
	require.ErrorContains(t, err, "a Namespace grant never covers Secrets")
	_, err = renderReader(t, readerComponent("vela-system", "ConfigMap", "vela-system", "settings", "v"))
	require.ErrorContains(t, err, renderscope.AnnotationReadableFrom)

	granted := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationReadableFrom: "*"}}}
	shared := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "shared"}, Data: map[string]string{"v": "shared"}}
	got, err = renderReader(t, readerComponent("vela-system", "ConfigMap", "shared", "settings", "v"), granted, shared)
	require.NoError(t, err)
	require.Equal(t, "shared", got, "the namespace grants read access")

	prev := renderscope.LegacyCrossNamespaceReads
	renderscope.LegacyCrossNamespaceReads = legacy.Audit
	t.Cleanup(func() { renderscope.LegacyCrossNamespaceReads = prev })
	got, err = renderReader(t, readerComponent("vela-system", "ConfigMap", "vela-system", "settings", "v"))
	require.NoError(t, err, "--legacy-cross-namespace-reads=audit keeps the old behaviour")
	require.Equal(t, "platform", got)
}
