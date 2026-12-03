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
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/kubeconfig"
)

const offlineSourceChild = "VELA_TEST_OFFLINE_SOURCE_CHILD"

// An offline dry-run with no kubeconfig resolves a source that reads the
// cluster against the objects given with -d. It runs in a child process: the
// shared client singletons it touches are process-wide, and without a
// kubeconfig the failure being guarded against is an exit, not an error.
func TestDryRunOfflineResolvesASourceWithoutAKubeconfig(t *testing.T) {
	if os.Getenv(offlineSourceChild) == "1" {
		runOfflineSourceDryRun()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDryRunOfflineResolvesASourceWithoutAKubeconfig$")
	cmd.Env = append(os.Environ(), offlineSourceChild+"=1", "KUBECONFIG=", "HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "the dry-run exited: %s", out)
	assert.Contains(t, string(out), "tier: gold")
}

func runOfflineSourceDryRun() {
	defer kubeconfig.AssumeUnavailable()()
	if err := utilfeature.DefaultMutableFeatureGate.SetFromMap(map[string]bool{string(features.EnableCelExpressions): true}); err != nil {
		fmt.Println(err)
		os.Exit(2)
	}
	opt := DryRunCmdOptions{
		ApplicationFiles: []string{"test-data/dry-run/offline-source/app.yaml"},
		DefinitionFile:   "test-data/dry-run/offline-source/definitions",
		OfflineMode:      true,
	}
	buff, err := DryRunApplication(&opt, common.Args{Schema: common.Scheme}, "", "default")
	if err != nil {
		fmt.Println(err)
		os.Exit(3)
	}
	fmt.Println(buff.String())
}
