/*
Copyright 2025 The KubeVela Authors.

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

package goloader

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeTrapModule writes a definition module whose code leaves a marker file
// whenever any of it runs: the cmd/register program (which needs no
// dependencies, so `go run` would succeed offline) and a definition package's
// init(). It returns the module directory and the marker path.
func writeTrapModule(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "executed")
	files := map[string]string{
		"go.mod": "module example.com/trap\n\ngo 1.21\n",
		"module.yaml": `apiVersion: core.oam.dev/v1beta1
kind: DefinitionModule
metadata:
  name: trap
spec:
  description: module whose code must not run when listed
`,
		"cmd/register/main.go": `package main

import (
	"fmt"
	"os"
)

func main() {
	_ = os.WriteFile(` + "`" + marker + "`" + `, []byte("register"), 0600)
	fmt.Print(` + "`" + `{"definitions":[{"name":"from-register","type":"component","cue":"x"}]}` + "`" + `)
}
`,
		"components/web.go": `package components

import (
	"os"

	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

func init() {
	_ = os.WriteFile(` + "`" + marker + "`" + `, []byte("init"), 0600)
}

func WebComponent() *defkit.ComponentDefinition {
	return defkit.NewComponent("web-service")
}
`,
		"traits/scaler.go": `package traits

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func ScalerTrait() *defkit.TraitDefinition {
	return defkit.NewTrait("scaler")
}
`,
		"sources/cfg.go": `package sources

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func ConfigSource() *defkit.SourceDefinition {
	return defkit.NewSource("config")
}
`,
	}
	for name, content := range files {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return dir, marker
}

func TestListModuleIsStatic(t *testing.T) {
	dir, marker := writeTrapModule(t)

	module, err := ListModule(context.Background(), dir, DefaultModuleLoadOptions())
	require.NoError(t, err)

	_, statErr := os.Stat(marker)
	assert.True(t, os.IsNotExist(statErr), "listing a module must not run any of its code")

	assert.Equal(t, "example.com/trap", module.ModulePath)
	assert.Equal(t, "trap", module.Metadata.Metadata.Name)
	got := map[string]string{}
	for _, d := range module.Definitions {
		assert.NoError(t, d.Error)
		assert.Empty(t, d.CUE, "a static listing generates no CUE")
		assert.NotEmpty(t, d.Definition.FilePath)
		got[d.Definition.Name] = d.Definition.Type
	}
	assert.Equal(t, map[string]string{
		"web-service": "component",
		"scaler":      "trait",
		"config":      "source",
	}, got, "names come from the defkit constructor literal; files are listed once")
	assert.Equal(t, 1, len(module.GetComponents()))
	assert.Equal(t, 1, len(module.GetSources()))
}

// A module directory below its go.mod is listed with its Go import path, not
// the directory holding go.mod.
func TestListModuleSubdirectoryModulePath(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/mono\n\ngo 1.21\n"), 0o600))
	sub := filepath.Join(root, "defs")
	require.NoError(t, os.MkdirAll(sub, 0o750))

	module, err := ListModule(context.Background(), sub, DefaultModuleLoadOptions())
	require.NoError(t, err)
	assert.Equal(t, "example.com/mono/defs", module.ModulePath)
}

func TestListModuleHonoursTypesAndPrefix(t *testing.T) {
	dir, _ := writeTrapModule(t)
	opts := DefaultModuleLoadOptions()
	opts.Types = []string{"trait"}
	opts.NamePrefix = "acme-"

	module, err := ListModule(context.Background(), dir, opts)
	require.NoError(t, err)
	require.Len(t, module.Definitions, 1)
	assert.Equal(t, "acme-scaler", module.Definitions[0].Definition.Name)
	assert.Equal(t, "trait", module.Definitions[0].Definition.Type)
}

func TestListModuleDefinitionsIsStatic(t *testing.T) {
	dir, marker := writeTrapModule(t)
	defs, err := ListModuleDefinitions(context.Background(), dir, DefaultModuleLoadOptions())
	require.NoError(t, err)
	_, statErr := os.Stat(marker)
	assert.True(t, os.IsNotExist(statErr))
	assert.Len(t, defs, 3)
}

func TestModuleCodeEnvDropsCredentials(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"HOME=/home/u",
		"GOPATH=/home/u/go",
		"GOPRIVATE=github.com/acme",
		"GOFLAGS=-mod=mod",
		"HTTPS_PROXY=http://proxy:3128",
		"SSH_AUTH_SOCK=/tmp/agent",
		"GIT_SSH_COMMAND=ssh -i k",
		"GITHUB_TOKEN=gh",
		"KUBECONFIG=/home/u/.kube/prod",
		"AWS_ACCESS_KEY_ID=a",
		"AWS_SECRET_ACCESS_KEY=b",
		"AWS_SESSION_TOKEN=c",
		"AZURE_CLIENT_SECRET=d",
		"ARM_CLIENT_SECRET=e",
		"GOOGLE_APPLICATION_CREDENTIALS=/k.json",
		"CLOUDSDK_AUTH_ACCESS_TOKEN=f",
		"ALIBABA_CLOUD_ACCESS_KEY_SECRET=g",
		"ALICLOUD_SECRET_KEY=h",
		"VAULT_TOKEN=i",
		"GH_TOKEN=gh2",
		"GITLAB_TOKEN=gl",
		"CI_JOB_TOKEN=ci",
		"HCLOUD_TOKEN=hc",
		"OS_PASSWORD=os",
		"TF_VAR_db_password=tf",
		"TF_TOKEN_app_terraform_io=tft",
		"KUBERNETES_SERVICE_HOST=10.0.0.1",
		"KUBERNETES_SERVICE_PORT=443",
		"KUBERNETES_PORT=tcp://10.0.0.1:443",
		"KUBERNETES_PORT_443_TCP_ADDR=10.0.0.1",
	}
	out := moduleCodeEnv(in)
	joined := strings.Join(out, "\n")
	for _, keep := range []string{"PATH=", "HOME=", "GOPATH=", "GOPRIVATE=", "GOFLAGS=", "HTTPS_PROXY=", "SSH_AUTH_SOCK=", "GIT_SSH_COMMAND="} {
		assert.Contains(t, joined, keep)
	}
	for _, drop := range []string{"AWS_", "AZURE_", "ARM_", "GOOGLE_", "CLOUDSDK_", "ALIBABA_CLOUD_", "ALICLOUD_", "VAULT_TOKEN", "/home/u/.kube/prod",
		"GITHUB_TOKEN", "GH_TOKEN", "GITLAB_TOKEN", "CI_JOB_TOKEN", "HCLOUD_TOKEN", "OS_PASSWORD", "TF_VAR_", "TF_TOKEN_",
		"KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT", "KUBERNETES_PORT"} {
		assert.NotContains(t, joined, drop)
	}
	assert.Contains(t, out, "KUBECONFIG="+os.DevNull, "client-go must not fall back to ~/.kube/config")
}

func TestRegistryProgramRunsWithoutCredentials(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	t.Setenv("KUBECONFIG", "/secret/kubeconfig")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s3cr3t")

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/envprobe\n\ngo 1.21\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "register"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "register", "main.go"), []byte(`package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Printf(`+"`"+`{"definitions":[{"name":%q,"type":"component","cue":"x"}]}`+"`"+`, os.Getenv("KUBECONFIG")+"|"+os.Getenv("AWS_SECRET_ACCESS_KEY"))
}
`), 0o600))

	results, err := LoadFromModuleWithRegistry(dir)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, os.DevNull+"|", results[0].Definition.Name)
}

// When the registry program prints something other than the JSON document,
// the error does not echo its output, which may hold literals from the
// module's definitions.
func TestRegistryProgramBadOutputIsNotEchoed(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/badout\n\ngo 1.21\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "register"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "register", "main.go"), []byte(`package main

import "fmt"

func main() { fmt.Print("password: hunter2") }
`), 0o600))

	_, err := LoadFromModuleWithRegistry(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse registry output")
	assert.NotContains(t, err.Error(), "hunter2")
}
