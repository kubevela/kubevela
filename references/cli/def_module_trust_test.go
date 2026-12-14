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
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/util"
)

func trustStreams(stdin string) (util.IOStreams, *bytes.Buffer) {
	var errOut bytes.Buffer
	return util.IOStreams{In: strings.NewReader(stdin), Out: io.Discard, ErrOut: &errOut}, &errOut
}

func withTerminal(t *testing.T, isTerminal bool) {
	t.Helper()
	old := moduleTrustStdinIsTerminal
	moduleTrustStdinIsTerminal = func(io.Reader) bool { return isTerminal }
	t.Cleanup(func() { moduleTrustStdinIsTerminal = old })
}

func TestConfirmModuleCodeLocalModulesNeedNoConsent(t *testing.T) {
	withTerminal(t, false)
	t.Setenv(TrustedModulesEnv, "")
	streams, _ := trustStreams("")
	require.NoError(t, confirmModuleCode(streams, t.TempDir(), "", false))
	require.NoError(t, confirmModuleCode(streams, "./defs", "", false))
}

func TestConfirmModuleCodeRefusesUntrustedRemoteModule(t *testing.T) {
	withTerminal(t, false)
	t.Setenv(TrustedModulesEnv, "")
	streams, _ := trustStreams("")
	err := confirmModuleCode(streams, "github.com/someone/defs@v1.0.0", "", false)
	require.Error(t, err)
	for _, hint := range []string{"--" + FlagTrustModule, TrustedModulesEnv, "vela def list-module", "github.com/someone/defs"} {
		assert.Contains(t, err.Error(), hint)
	}
}

func TestConfirmModuleCodeTrustFlag(t *testing.T) {
	withTerminal(t, false)
	t.Setenv(TrustedModulesEnv, "")
	streams, _ := trustStreams("")
	require.NoError(t, confirmModuleCode(streams, "github.com/someone/defs", "v1.0.0", true))
}

func TestConfirmModuleCodeAllowlist(t *testing.T) {
	withTerminal(t, false)
	t.Setenv(TrustedModulesEnv, "github.com/myorg/*, gitlab.example.com/platform")
	streams, _ := trustStreams("")
	for _, ref := range []string{
		"github.com/myorg/defs@v1.2.0",
		"github.com/myorg/defs/sub",
		"gitlab.example.com/platform",
		"gitlab.example.com/platform/defs@latest",
	} {
		assert.NoError(t, confirmModuleCode(streams, ref, "", false), ref)
	}
	for _, ref := range []string{
		"github.com/myorgevil/defs",
		"github.com/myorg", // the pattern github.com/myorg/* needs a path element under it
		"gitlab.example.com/platformx",
		"github.com/other/defs",
	} {
		assert.Error(t, confirmModuleCode(streams, ref, "", false), ref)
	}
}

func TestConfirmModuleCodePromptsOnTerminal(t *testing.T) {
	withTerminal(t, true)
	t.Setenv(TrustedModulesEnv, "")

	streams, errOut := trustStreams("y\n")
	require.NoError(t, confirmModuleCode(streams, "github.com/someone/defs", "v1.0.0", false))
	assert.Contains(t, errOut.String(), "github.com/someone/defs@v1.0.0")

	streams, _ = trustStreams("n\n")
	assert.Error(t, confirmModuleCode(streams, "github.com/someone/defs", "v1.0.0", false))

	streams, _ = trustStreams("")
	assert.Error(t, confirmModuleCode(streams, "github.com/someone/defs", "v1.0.0", false), "no answer (EOF) is no")
}

// A directory in the working directory named like a module path is not taken
// as the user's own module without consent: `vela def apply-module
// github.com/org/defs` in a cloned repository holding such a directory would
// otherwise run its code silently. A plain relative directory name, or ./ and
// absolute paths, stay local.
func TestConfirmModuleCodeModulePathShapedLocalDirNeedsConsent(t *testing.T) {
	withTerminal(t, false)
	t.Setenv(TrustedModulesEnv, "")
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Join("github.com", "org", "defs"), 0o750))
	require.NoError(t, os.MkdirAll("defs", 0o750))
	require.NoError(t, os.MkdirAll("my.defs", 0o750))
	streams, _ := trustStreams("")

	err := confirmModuleCode(streams, "github.com/org/defs", "", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "./github.com/org/defs", "the error says how to use the local directory")
	require.NoError(t, confirmModuleCode(streams, "./github.com/org/defs", "", false))
	require.NoError(t, confirmModuleCode(streams, "github.com/org/defs", "", true))
	t.Setenv(TrustedModulesEnv, "github.com/org/*")
	assert.Error(t, confirmModuleCode(streams, "github.com/org/defs", "", false), "the allowlist trusts the remote module, not a local look-alike")
	require.NoError(t, confirmModuleCode(streams, "defs", "", false))
	require.NoError(t, confirmModuleCode(streams, "my.defs", "", false), "a single directory name is not module-path shaped")
}

// The commands refuse an untrusted remote module before they download or
// build anything.
func TestModuleCommandsRefuseUntrustedRemoteModule(t *testing.T) {
	withTerminal(t, false)
	t.Setenv(TrustedModulesEnv, "")
	streams, _ := trustStreams("")
	ref := "example.invalid/untrusted/defs"
	ctx := context.Background()

	err := validateModule(ctx, common.Args{}, streams, ref, "v1.0.0", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), FlagTrustModule)

	err = genModule(ctx, streams, ref, genModuleOptions{version: "v1.0.0", outputDir: t.TempDir()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), FlagTrustModule)

	err = applyModule(ctx, common.Args{}, streams, ref, applyModuleOptions{version: "v1.0.0", dryRun: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), FlagTrustModule)
}
