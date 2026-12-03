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
	"os"
	"path/filepath"
	"testing"

	"github.com/kubevela/pkg/cue/cuex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

// externalPackagesOn turns cluster package loading on for the test and back to
// what it was afterwards.
func externalPackagesOn(t *testing.T) {
	t.Helper()
	was := cuex.EnableExternalPackageForDefaultCompiler
	cuex.EnableExternalPackageForDefaultCompiler = true
	t.Cleanup(func() { cuex.EnableExternalPackageForDefaultCompiler = was })
}

// Packaging and pushing lint the addon offline: they never load CUE packages
// from whatever cluster the kubeconfig names.
func TestAddonPackageAndPushLintOffline(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")

	t.Run("package", func(t *testing.T) {
		externalPackagesOn(t)
		cmd := NewAddonPackageCommand(common.Args{})
		cmd.SetErr(&bytes.Buffer{})
		require.Error(t, cmd.RunE(cmd, []string{missing}))
		require.False(t, cuex.EnableExternalPackageForDefaultCompiler)
	})

	t.Run("push", func(t *testing.T) {
		externalPackagesOn(t)
		cmd := NewAddonPushCommand(common.Args{}, cmdutil.IOStreams{})
		cmd.SetOut(&bytes.Buffer{})
		require.Error(t, cmd.RunE(cmd, []string{missing, "oci://127.0.0.1:1/addons"}))
		require.False(t, cuex.EnableExternalPackageForDefaultCompiler)
	})
}

// vela addon plan plans an addon directory without a cluster.
func TestAddonPlanCommandPlansADirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kit")
	files := map[string]string{
		"metadata.yaml": "name: kit\nversion: 1.0.0\nsystem:\n  vela: \">=1.12.0\"\n",
		"template.cue":  "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"parameter.cue": "parameter: {\n\tinstallWith: *\"helm\" | \"flux\"\n\tgateway:     *\"install\" | \"existing\"\n}\n",
		"metadata.cue": `scenarios: {
	flux: {label: "the Flux installer", when: parameter.installWith == "flux", example: parameter: installWith: "flux"}
	gateway: {label: "an existing Gateway", when: parameter.gateway == "existing", example: parameter: gateway: "existing"}
}
dependencies: [{name: "fluxcd", version: ">=2.3.0", scenario: "flux"}]
`,
	}
	for name, data := range files {
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
	}
	run := func(args ...string) (string, error) {
		c := common.Args{}
		c.SetClient(fake.NewClientBuilder().Build())
		cmd := NewAddonPlanCommand(c)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	out, err := run(dir, "installWith=flux", "gateway=existing")
	require.NoError(t, err)
	assert.Equal(t, "Plan for kit 1.0.0\n"+
		"  Scenarios     flux (the Flux installer), gateway (an existing Gateway)\n"+
		"  Requirements  vela >=1.12.0\n"+
		"  Dependencies  fluxcd >=2.3.0 (the Flux installer)\n", out)

	out, err = run(dir)
	require.NoError(t, err)
	assert.Equal(t, "Plan for kit 1.0.0\n"+
		"  Scenarios     none hold; not: flux, gateway\n"+
		"  Requirements  vela >=1.12.0\n", out)

	_, err = run(dir, "--apis", "gateway=true")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown flag: --apis")

	_, err = run(dir, "installWith=argo")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon kit: parameter installWith")
}

// vela addon plan fetches a crate the addon imports to check the
// parameters metadata.cue passes it, through the cluster's crate
// registries; --offline leaves them to the enable.
func TestAddonPlanChecksImportedCrateParameters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kit")
	files := map[string]string{
		"metadata.yaml":       "name: kit\nversion: 1.0.0\n",
		"template.cue":        "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"parameter.cue":       "parameter: {\n\tteam: *\"core\" | string\n}\n",
		"metadata.cue":        "crates: \"aws-s3\": parameters: tags: team: parameter.team\n",
		"crates/_imports.cue": "imports: [{crate: \"aws-s3\", registry: \"catalog\", version: \"1.0.0\"}]\n",
	}
	for name, data := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
	}
	run := func(args ...string) (string, error) {
		c := common.Args{}
		c.SetClient(fake.NewClientBuilder().Build())
		cmd := NewAddonPlanCommand(c)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	_, err := run(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon kit: fetch crate aws-s3 to check its parameters: ")

	out, err := run(dir, "--offline")
	require.NoError(t, err)
	assert.Equal(t, "Plan for kit 1.0.0\n"+
		`  Crates  aws-s3: parameters tags={"team":"core"}`+"\n"+
		"Note: --offline fetches no crates, so the parameters of crate aws-s3 are checked when the addon is enabled\n", out)
}

// vela addon plan of an installed addon plans with the parameters it was
// enabled with, as enable and upgrade do, those given overriding them.
func TestAddonPlanMergesTheInstalledParameters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kit")
	files := map[string]string{
		"metadata.yaml": "name: kit\nversion: 1.0.0\n",
		"template.cue":  "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"parameter.cue": "parameter: {\n\tinstallWith: *\"helm\" | \"flux\"\n\tgateway:     *\"install\" | \"existing\"\n}\n",
		"metadata.cue": `scenarios: {
	flux: {label: "the Flux installer", when: parameter.installWith == "flux", example: parameter: installWith: "flux"}
	gateway: {label: "an existing Gateway", when: parameter.gateway == "existing", example: parameter: gateway: "existing"}
}
`,
	}
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, data := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
	}
	installed := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "addon-secret-kit", Namespace: "vela-system"},
		Data: map[string][]byte{pkgaddon.AddonParameterDataKey: []byte(`{"installWith":"flux"}`)}}
	run := func(args ...string) string {
		c := common.Args{}
		c.SetClient(fake.NewClientBuilder().WithObjects(installed).Build())
		cmd := NewAddonPlanCommand(c)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		require.NoError(t, cmd.Execute())
		return out.String()
	}

	assert.Contains(t, run(dir), "  Scenarios  flux (the Flux installer); not: gateway\n")
	assert.Contains(t, run(dir, "gateway=existing"), "  Scenarios  flux (the Flux installer), gateway (an existing Gateway)\n")
	assert.Contains(t, run(dir, "installWith=helm"), "  Scenarios  none hold; not: flux, gateway\n")
	assert.Contains(t, run(dir, "--offline"), "  Scenarios  none hold; not: flux, gateway\n", "offline reads nothing from the cluster")
}
