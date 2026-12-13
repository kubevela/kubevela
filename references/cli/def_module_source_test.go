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

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/definition"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/util"
)

// sourceModuleGo is the shipped configmap-local source, authored in defkit.
const sourceModuleGo = `package sources

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

// ConfigMapLocalSource reads a ConfigMap from the Application's namespace.
func ConfigMapLocalSource() *defkit.SourceDefinition {
	return defkit.NewSource("configmap-local").
		Description("Reads a ConfigMap's data from the Application's own namespace on the hub, or, with from: placement, from the cluster being rendered for. Values are strings, as Kubernetes stores them.").
		WithImports("vela/kube").
		Schema(defkit.Map("data").Of(defkit.ParamTypeString)).
		StorageTTL("5m").
		OnStaleFailure(defkit.StaleUseStale).
		Params(defkit.String("name").Description("Name of the ConfigMap"),
			defkit.String("from").Values("hub", "placement").Default("hub").Description("Where to read it. hub (the default) reads the Application's own namespace on the hub, wherever the component is placed. placement reads the cluster the component is rendered for: on the hub, the Application's own namespace; on another cluster, the namespace the Application's topology placed the component in.")).
		TemplateBody("// On a managed cluster, the placement namespace is one the Application's topology deploys\n// to, which the project is permitted to use. On the hub, a placement namespace could be\n// another project's: the read runs as the controller, so it stays in the Application's own.\n_onSpoke: parameter.from == \"placement\" && context.cluster != \"local\" && context.cluster != \"\"\n_cluster: [if _onSpoke {context.cluster}, \"local\"][0]\n_namespace: [if _onSpoke {context.namespace}, context.appNamespace][0]\n\n_cm: kube.#Get & {\n\t$params: {\n\t\tcluster: _cluster\n\t\tresource: {\n\t\t\tapiVersion: \"v1\"\n\t\t\tkind:       \"ConfigMap\"\n\t\t\tmetadata: {\n\t\t\t\tname:      parameter.name\n\t\t\t\tnamespace: _namespace\n\t\t\t}\n\t\t}\n\t}\n}\n\noutput: data: _cm.$returns.data")
}
`

// TestGoAuthoredSourceThroughTheModuleCommands compiles a defkit module
// holding a source, so it needs the Go toolchain and this checkout's module.
func TestGoAuthoredSourceThroughTheModuleCommands(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a Go definition module")
	}
	dir := writeFiles(t, map[string]string{
		"go.mod":                     "module example.com/srcdefs\n\ngo 1.27\n",
		"module.yaml":                "apiVersion: core.oam.dev/v1beta1\nkind: DefinitionModule\nmetadata:\n  name: src-defs\n",
		"sources/configmap_local.go": sourceModuleGo,
	})

	// gen-module writes it under sources/
	genDir := filepath.Join(t.TempDir(), "gen")
	var buf bytes.Buffer
	streams := util.IOStreams{In: os.Stdin, Out: &buf, ErrOut: &buf}
	cmd := NewDefinitionGenModuleCommand(common.Args{}, streams)
	cmd.SetArgs([]string{dir, "-o", genDir})
	require.NoError(t, cmd.Execute(), buf.String())
	files, err := filepath.Glob(filepath.Join(genDir, "sources", "*.cue"))
	require.NoError(t, err)
	require.Len(t, files, 1, buf.String())
	generated, err := os.ReadFile(files[0])
	require.NoError(t, err)

	// apply-module builds a SourceDefinition from it, with its cache key generated
	def := definition.Definition{}
	require.NoError(t, def.FromCUEString(string(generated), nil))
	assert.Equal(t, v1beta1.SourceDefinitionKind, def.GetKind())
	assert.Equal(t, "configmap-local", def.GetName())
	assert.Contains(t, def.GetAnnotations(), cachekey.RulesAnnotation)

	// publish-module publishes what gen-module generates
	var got pushed
	o := modulePublisher(false, &got)
	o.dir, o.version = dir, "1.0.0"
	require.NoError(t, o.run(context.Background(), nil, &bytes.Buffer{}))
	published := publishedModule(t, got)
	require.Len(t, published.Definitions, 1)
	assert.Equal(t, generatedModule(t, genDir, "src-defs").Definitions, published.Definitions)

	// vela def test runs the shipped source's tests against it
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("source tests need envtest's binaries (KUBEBUILDER_ASSETS)")
	}
	cases, err := os.ReadFile("../../vela-templates/definitions/internal/source/configmap-local_test.cue")
	require.NoError(t, err)
	// gen-module names the file after the Go function; a case finds its
	// definition by the definition's own name
	testDir := writeFiles(t, map[string]string{
		"configmap-local.cue":      string(generated),
		"configmap-local_test.cue": string(cases),
	})
	test := NewDefinitionTestCommand()
	initCommand(test)
	var out bytes.Buffer
	test.SetOut(&out)
	test.SetArgs([]string{testDir})
	require.NoError(t, test.Execute(), out.String())
}
