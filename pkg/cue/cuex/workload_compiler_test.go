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
	"cuelang.org/go/cue/cuecontext"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// TestWorkloadCompilerPackageSetIsDeliberate pins what component, trait and
// default-scope policy templates can import. kube is the gated read schema.
func TestWorkloadCompilerPackageSetIsDeliberate(t *testing.T) {
	var names []string
	for _, p := range WorkloadPackages() {
		names = append(names, p.GetName())
	}
	require.ElementsMatch(t, []string{"base64", "cue", "kube"}, names,
		"the workload package set changed: these templates may not write or reach the network")
}

func TestWorkloadCompilerHasNoWritesOrNetwork(t *testing.T) {
	v, err := WorkloadCompiler.Get().CompileString(context.Background(), "import \"vela/kube\"\noutput: x: kube.#Apply.#do\n")
	require.NoError(t, err)
	require.Error(t, v.LookupPath(cue.ParsePath("output.x")).Err(), "no #Apply")
	v, err = WorkloadCompiler.Get().CompileString(context.Background(), "import \"vela/http\"\noutput: x: http.#Do.#do\n")
	if err == nil {
		err = v.Err()
	}
	require.ErrorContains(t, err, `builtin package "vela/http" undefined`)
	v, err = WorkloadCompiler.Get().CompileString(context.Background(), "import \"vela/kube\"\noutput: x: kube.#Get.#do\n")
	require.NoError(t, err)
	require.NoError(t, v.LookupPath(cue.ParsePath("output.x")).Err(), "the read schema stays, so existing templates compile")
}

func TestCheckWorkloadTemplate(t *testing.T) {
	for name, src := range map[string]string{
		"kube.#Apply in a hidden field": "import \"vela/kube\"\n_w: kube.#Apply & {}\n",
		"aliased kube.#Patch":           "import k \"vela/kube\"\n_w: k.#Patch & {}\n",
		"vela/http":                     "import \"vela/http\"\n_h: http.#Do & {}\n",
		"vela/config":                   "import \"vela/config\"\n",
	} {
		require.Error(t, CheckWorkloadTemplate(src), name)
	}
	require.NoError(t, CheckWorkloadTemplate("import \"vela/kube\"\n_r: kube.#Get & {}\n"))
	require.NoError(t, CheckWorkloadTemplate("not { valid cue"), "a template that does not parse is left to compilation")
}

// The audit detail names the Application namespace and the definition, so the
// log says which definition relies on the flag and is throttled per definition.
func TestGatedReadDetailNamesTheDefinition(t *testing.T) {
	prev := LegacyWorkloadReadProviders
	LegacyWorkloadReadProviders = legacy.Off
	t.Cleanup(func() { LegacyWorkloadReadProviders = prev })
	fn := gatedRead("kube", "#Get", cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) { return v, nil }))
	ctx := renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
		renderscope.DefinitionRef{Kind: "TraitDefinition", Name: "reader", Namespace: "team-b"})
	_, err := fn.Call(ctx, cuecontext.New().CompileString("{}"))
	require.ErrorContains(t, err, "kube.#Get is not available in component, trait or policy templates "+
		"(TraitDefinition reader in namespace team-b, Application namespace team-a)")
	_, err = fn.Call(context.Background(), cuecontext.New().CompileString("{}"))
	require.ErrorContains(t, err, "kube.#Get is not available in component, trait or policy templates;", "no scope, no suffix")
}
