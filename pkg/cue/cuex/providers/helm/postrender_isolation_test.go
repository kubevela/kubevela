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

package helm

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/kustomize/api/resmap"
	"sigs.k8s.io/kustomize/kyaml/filesys"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// isolationBudget is what the isolation tests give the child: enough for a
// real template on a loaded machine, far less than runawayTemplate takes.
var isolationBudget = subproc.Limits{Memory: 256 << 20, Timeout: 2 * time.Second}

// runawayTemplate takes about 12s of CPU for each resource on an idle machine
// and allocates nothing it keeps, so it stops on the time budget, and without
// the child it would run on in-process past its step's deadline.
const runawayTemplate = `import "list"
_L: list.Range(0, 200, 1)
_n: len([for a in _L for b in _L for c in _L if a+b+c < len(context.resource.kind)-100 {a}])
patch: metadata: labels: n: "\(_n)"`

const labelTemplate = `patch: metadata: labels: team: context.appName`

func enableIsolation(t *testing.T) {
	t.Helper()
	prev := subproc.SetEnabled(true)
	prevLimits := subproc.DefaultLimits()
	subproc.SetDefaultLimits(isolationBudget)
	origSlots := cueEvalSlots
	cueEvalSlots = make(chan struct{}, 1)
	t.Cleanup(func() {
		subproc.SetEnabled(prev)
		subproc.SetDefaultLimits(prevLimits)
		cueEvalSlots = origSlots
	})
}

func postRender(template string) (string, error) {
	r := &cuePostRenderer{ctx: context.Background(), params: &CUEParams{Template: template}, velaCtx: &ContextParams{AppName: "shop"}}
	out, err := r.Run(bytes.NewBufferString(edgeDeployment))
	if err != nil {
		return "", err
	}
	return out.String(), nil
}

func TestPostRenderRefusesTemplatesNestedTooDeeply(t *testing.T) {
	deep := "x: " + strings.Repeat("[", nesting.MaxDepth+1) + strings.Repeat("]", nesting.MaxDepth+1)
	_, err := postRender("patch: metadata: labels: a: \"1\"\n" + deep)
	require.ErrorContains(t, err, "cue post-renderer: invalid template: CUE is nested deeper than 1000 levels")

	// Not parsed to look for a patch field either: counted as one, so the
	// renderer runs and refuses it rather than the upgrade being skipped.
	require.True(t, templateCanPatch(deep))
}

func TestPostRenderRefusesOversizedTemplates(t *testing.T) {
	big := labelTemplate + "\n// " + strings.Repeat("x", maxPostRenderTemplateBytes)
	_, err := postRender(big)
	require.ErrorContains(t, err, "cue post-renderer: invalid template: the template is")
	require.True(t, templateCanPatch("// "+strings.Repeat("x", maxPostRenderTemplateBytes)))

	out, err := postRender(labelTemplate)
	require.NoError(t, err)
	require.Contains(t, out, "team: shop")
}

func TestPostRenderEvaluatesInTheChild(t *testing.T) {
	t.Run("a runaway template is stopped and holds no slot", func(t *testing.T) {
		enableIsolation(t)
		before := subproc.Spawns()
		start := time.Now()
		_, err := postRender(runawayTemplate)
		require.ErrorContains(t, err, "cue post-renderer: the template did not finish within 2s in the isolated evaluator")
		require.Greater(t, subproc.Spawns(), before)
		// Killed at its budget, well before the in-process step deadline.
		require.Less(t, time.Since(start), isolationBudget.Timeout+3*time.Second)
		// Nothing of it runs in-process: the only slot is free at once.
		require.Equal(t, 0, len(cueEvalSlots), "an in-process evaluation still holds a slot")
		out, err := postRender(labelTemplate)
		require.NoError(t, err)
		require.Contains(t, out, "team: shop")
	})

	inProcess := func(template string) (string, error) {
		prev := subproc.SetEnabled(false)
		defer subproc.SetEnabled(prev)
		return postRender(template)
	}

	t.Run("a normal template renders as it does in-process, and is remembered", func(t *testing.T) {
		want, err := inProcess(labelTemplate)
		require.NoError(t, err)
		enableIsolation(t)
		subproc.ForgetResultsForTest()
		before := subproc.Spawns()
		for i := 0; i < 2; i++ {
			got, err := postRender(labelTemplate)
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
		require.Equal(t, before+1, subproc.Spawns())
	})

	t.Run("a first evaluation in the child is not repeated in-process", func(t *testing.T) {
		want, err := inProcess(labelTemplate)
		require.NoError(t, err)
		enableIsolation(t)
		subproc.ForgetResultsForTest()
		// The only in-process slot is taken, so anything evaluated in-process fails.
		origTimeout := cueEvalTimeout
		cueEvalTimeout = 200 * time.Millisecond
		t.Cleanup(func() { cueEvalTimeout = origTimeout })
		cueEvalSlots <- struct{}{}
		t.Cleanup(func() { <-cueEvalSlots })
		before := subproc.Spawns()
		got, err := postRender(labelTemplate)
		require.NoError(t, err, "the child's manifests were not used")
		require.Equal(t, want, got)
		require.Equal(t, before+1, subproc.Spawns())
		// Remembered: no child, so it is evaluated in-process, here without a slot.
		_, err = postRender(labelTemplate)
		require.ErrorContains(t, err, "slot was free")
		require.Equal(t, before+1, subproc.Spawns())
	})

	t.Run("a template in error is reported as it is in-process", func(t *testing.T) {
		const conflict = `patch: metadata: labels: a: "1" & "2"`
		_, want := inProcess(conflict)
		require.Error(t, want)
		enableIsolation(t)
		before := subproc.Spawns()
		_, err := postRender(conflict)
		require.EqualError(t, err, want.Error())
		require.Equal(t, before+1, subproc.Spawns())
	})

	t.Run("with isolation off nothing is spawned", func(t *testing.T) {
		prev := subproc.SetEnabled(false)
		defer subproc.SetEnabled(prev)
		before := subproc.Spawns()
		_, err := postRender(labelTemplate)
		require.NoError(t, err)
		require.Equal(t, before, subproc.Spawns())
	})
}

func TestKustomizeRunIsBounded(t *testing.T) {
	origTimeout, origRun := cueEvalTimeout, runKustomize
	release := make(chan struct{})
	// The run the renderer gave up on goes on in its own goroutine, which read runKustomize to
	// call it; restoring the variable waits for it to end, so the two do not race.
	finished := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		<-finished
		cueEvalTimeout, runKustomize = origTimeout, origRun
	})
	cueEvalTimeout = 100 * time.Millisecond
	runKustomize = func(fs filesys.FileSystem) (resmap.ResMap, error) {
		defer close(finished)
		<-release
		return nil, errors.New("released")
	}
	r := &kustomizePostRenderer{ctx: context.Background(), params: &KustomizeParams{Images: []interface{}{
		map[string]interface{}{"name": "nginx", "newTag": "1.27"},
	}}}
	start := time.Now()
	_, err := r.Run(bytes.NewBufferString(edgeDeployment))
	require.ErrorContains(t, err, "kustomize post-renderer: the kustomization did not finish within 100ms")
	require.Less(t, time.Since(start), 5*time.Second)
}
