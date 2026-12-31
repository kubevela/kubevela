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
	"fmt"
	"testing"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

var readerSources int

// readerSource is a SourceDefinition in namespace whose template reads the
// ConfigMap or Secret named by kind/ns/name. Each has its own template text,
// so no case is answered from another's cached result.
func readerSource(namespace, kind, ns, name, field string) *v1beta1.SourceDefinition {
	readerSources++
	return &v1beta1.SourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "reader", Namespace: namespace},
		Spec: v1beta1.SourceDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: `
import "vela/kube"
schema: {v: string}
$internal: {key: "reader", keyInputs: []}
parameter: {}
_s: kube.#Get & {$params: resource: {apiVersion: "v1", kind: "` + kind + `", metadata: {name: "` + name + `", namespace: "` + ns + `"}}}
output: v: _s.$returns.data.` + field + `
// case ` + fmt.Sprint(readerSources) + `
`}}},
	}
}

var plainComponent = &v1beta1.ComponentDefinition{
	ObjectMeta: metav1.ObjectMeta{Name: "plain", Namespace: "vela-system"},
	Spec: v1beta1.ComponentDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: `
output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: context.name, data: v: parameter.v}
parameter: v: string
`}}},
}

func renderWithSource(t *testing.T, src *v1beta1.SourceDefinition, extra ...client.Object) (string, error) {
	t.Helper()
	return renderWithSourceType(t, "reader", src, extra...)
}

// renderWithSourceType renders an Application whose source s has type typ.
func renderWithSourceType(t *testing.T, typ string, src *v1beta1.SourceDefinition, extra ...client.Object) (string, error) {
	t.Helper()
	objs := append([]client.Object{src, plainComponent,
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
		Spec: v1beta1.ApplicationSpec{
			Sources:    []v1beta1.ApplicationSource{{Name: "s", Type: typ}},
			Components: []oamcommon.ApplicationComponent{{Name: "app", Type: "plain", Properties: &runtime.RawExtension{Raw: []byte(`{"v":"$(source.s.v)"}`)}}},
		},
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

func TestSourceReadsAreConfinedToTheApplicationNamespace(t *testing.T) {
	got, err := renderWithSource(t, readerSource("team-a", "ConfigMap", "team-a", "settings", "v"))
	require.NoError(t, err)
	require.Equal(t, "mine", got, "own namespace")

	for _, defNs := range []string{"team-a", "vela-system"} {
		_, err = renderWithSource(t, readerSource(defNs, "Secret", "vela-system", "platform-creds", "token"))
		require.ErrorContains(t, err, "a Namespace grant never covers Secrets", "a %s source may not read a vela-system Secret", defNs)
		_, err = renderWithSource(t, readerSource(defNs, "ConfigMap", "vela-system", "settings", "v"))
		require.ErrorContains(t, err, renderscope.AnnotationReadableFrom, "%s source, no grant", defNs)
	}

	granted := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationReadableFrom: "*"}}}
	shared := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "shared"}, Data: map[string]string{"v": "shared"}}
	got, err = renderWithSource(t, readerSource("team-a", "ConfigMap", "shared", "settings", "v"), granted, shared)
	require.NoError(t, err)
	require.Equal(t, "shared", got, "the namespace grants read access")

	prev := renderscope.LegacyCrossNamespaceReads
	renderscope.LegacyCrossNamespaceReads = legacy.Audit
	t.Cleanup(func() { renderscope.LegacyCrossNamespaceReads = prev })
	got, err = renderWithSource(t, readerSource("vela-system", "ConfigMap", "vela-system", "settings", "v"))
	require.NoError(t, err, "--legacy-cross-namespace-reads=audit keeps the old behaviour")
	require.Equal(t, "platform", got)
}

// A source's refused read names the SourceDefinition whose template made it,
// and the definition it was resolved for.
func TestSourceReadRefusalNamesTheSourceDefinition(t *testing.T) {
	_, err := renderWithSource(t, readerSource("vela-system", "ConfigMap", "vela-system", "settings", "v"))
	require.ErrorContains(t, err, "SourceDefinition reader (namespace vela-system), resolved for ComponentDefinition plain (namespace vela-system), for an Application in team-a may not read ConfigMap vela-system/settings")
}

// A crate's source is referred to as crate/v<N>/name and installed as crate-v<N>-name; a refusal
// names the SourceDefinition as it is installed.
func TestCrateSourceReadRefusalNamesTheInstalledSourceDefinition(t *testing.T) {
	src := readerSource("vela-system", "ConfigMap", "vela-system", "settings", "v")
	src.Name = "kit-v1-reader"
	src.Labels = naming.IdentityLabels("kit", "v1", "reader")
	src.Annotations = map[string]string{naming.AnnoFullNameKey: naming.FullName("kit", "v1", "reader")}
	src.Spec.Crate, src.Spec.APIVersion = "kit", "v1"
	_, err := renderWithSourceType(t, "kit/v1/reader", src)
	require.ErrorContains(t, err, "SourceDefinition kit-v1-reader (namespace vela-system), resolved for ComponentDefinition plain")
}

// The definition a source is resolved for lends it nothing: vela/platform
// answers the SourceDefinition by where that one is installed.
func TestAPlatformPackageIsRefusedToATenantSourceBehindAPlatformComponent(t *testing.T) {
	info := func(namespace string) *v1beta1.SourceDefinition {
		src := readerSource(namespace, "", "", "", "")
		readerSources++
		src.Spec.Schematic.CUE.Template = `
import "vela/platform"
schema: {v: string}
$internal: {key: "reader", keyInputs: []}
parameter: {}
_i: platform.#Info & {$params: {}}
output: v: _i.$returns.namespace
// case ` + fmt.Sprint(readerSources) + `
`
		return src
	}
	got, err := renderWithSource(t, info("vela-system"))
	require.NoError(t, err)
	require.Equal(t, "vela-system", got)

	_, err = renderWithSource(t, info("team-a"))
	require.ErrorContains(t, err, "SourceDefinition reader (namespace team-a) may not call vela/platform #Info")
}
