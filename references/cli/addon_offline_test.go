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
	"path/filepath"
	"testing"

	"github.com/kubevela/pkg/cue/cuex"
	"github.com/stretchr/testify/require"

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
