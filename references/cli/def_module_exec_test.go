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

package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/util"
)

// TestListModuleRunsNoModuleCode lists a module whose cmd/register program
// (dependency free, so `go run` would succeed) leaves a marker when it runs.
func TestListModuleRunsNoModuleCode(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "executed")
	write := func(name, content string) {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	write("go.mod", "module example.com/trap\n\ngo 1.21\n")
	write("cmd/register/main.go", "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() {\n\t_ = os.WriteFile(`"+marker+"`, nil, 0600)\n\tfmt.Print(`{\"definitions\":[{\"name\":\"from-register\",\"type\":\"component\",\"cue\":\"x\"}]}`)\n}\n")
	write("components/web.go", "package components\n\nimport \"github.com/oam-dev/kubevela/pkg/definition/defkit\"\n\nfunc WebComponent() *defkit.ComponentDefinition {\n\treturn defkit.NewComponent(\"web-service\")\n}\n")

	var out bytes.Buffer
	streams := util.IOStreams{In: &bytes.Buffer{}, Out: &out, ErrOut: &out}
	require.NoError(t, listModule(context.Background(), streams, dir, listModuleOptions{}))

	_, err := os.Stat(marker)
	assert.True(t, os.IsNotExist(err), "vela def list-module must not run module code")
	assert.Contains(t, out.String(), "NAME")
	assert.Contains(t, out.String(), "web-service")
	assert.NotContains(t, out.String(), "from-register")
	assert.Contains(t, out.String(), "Components:     1")
}

func TestModuleCodeNotice(t *testing.T) {
	var out, errOut bytes.Buffer
	streams := util.IOStreams{In: &bytes.Buffer{}, Out: &out, ErrOut: &errOut}

	noticeModuleCodeRuns(streams, "github.com/acme/defs", "v1.2.0")
	assert.Empty(t, out.String(), "the notice goes to stderr so piped output is unchanged")
	assert.Contains(t, errOut.String(), "github.com/acme/defs@v1.2.0")
	assert.Contains(t, errOut.String(), "will build and run")

	errOut.Reset()
	noticeModuleCodeRuns(streams, "./local-defs", "")
	assert.Contains(t, errOut.String(), "./local-defs")
	assert.NotContains(t, errOut.String(), "@")
}
