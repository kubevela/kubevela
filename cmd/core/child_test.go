/*
Copyright 2021 The KubeVela Authors.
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

package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// CI's e2e image runs vela-core as this package's test binary (go test -c, started with
// __DEVEL__E2E), and the admission evaluator re-executes the running binary as its child. The
// test binary must then act as the child, as main does, rather than run its tests: otherwise the
// child prints the test runner's output and exits 0, and every guarded admission is refused.
func TestTestBinaryServesAsItsOwnChild(t *testing.T) {
	if os.Getenv(subproc.EnvChild) == "1" {
		t.Skip("running as a child")
	}
	cmd := exec.Command(os.Args[0]) //nolint:gosec // re-runs this test binary
	cmd.Env = append(os.Environ(), subproc.EnvChild+"=1")
	cmd.Stdin = strings.NewReader(`{"op":"no-such-op"}`)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	require := func(ok bool, msg string) {
		t.Helper()
		if !ok {
			t.Fatalf("%s\nstdout: %s\nstderr: %s", msg, stdout.String(), stderr.String())
		}
	}
	require(err != nil, "the child accepted an unknown op")
	require(!strings.Contains(stdout.String(), "PASS") && !strings.Contains(stdout.String(), "this is e2e test"),
		"the binary ran its tests instead of acting as the child")
	require(strings.Contains(stderr.String(), `unknown op "no-such-op"`), "the child did not read the request")
}
