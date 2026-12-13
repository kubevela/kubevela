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

package application

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubevela/pkg/cue/cuex"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
	"github.com/oam-dev/kubevela/pkg/webhook/utils/guardtest"
)

// The Application webhook renders an Application's components with its
// parameters. The shipped templates are linear in the size of their lists, but
// under this branch's CUE evaluator a webservice with 20000 volumes still
// takes tens of seconds, in vela-core. Applications whose
// parameters are large enough to drive that are rendered first in the bounded
// child; the rest, which is nearly all of them, are not, and
// cost nothing more.

const budgetNS = "team-a"

// budgetShippedDefinition reads a ComponentDefinition from the vela-core chart.
func budgetShippedDefinition(t *testing.T, name string) *v1beta1.ComponentDefinition {
	t.Helper()
	raw, err := os.ReadFile("../../../../../charts/vela-core/templates/defwithtemplate/" + name + ".yaml")
	require.NoError(t, err)
	src := strings.ReplaceAll(string(raw), `{{ include "systemDefinitionNamespace" . }}`, oam.SystemDefinitionNamespace)
	def := &v1beta1.ComponentDefinition{}
	require.NoError(t, yaml.Unmarshal([]byte(src), def))
	return def
}

func budgetHandler(objs ...client.Object) *ValidatingHandler {
	scheme := runtime.NewScheme()
	_ = v1beta1.AddToScheme(scheme)
	return &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()}
}

func budgetComponentErrors(h *ValidatingHandler, app *v1beta1.Application) string {
	var msgs []string
	// As Handle does before validating.
	ctx := oamutil.SetNamespaceInCtx(context.Background(), app.Namespace)
	for _, e := range h.ValidateComponents(ctx, app) {
		msgs = append(msgs, e.Error())
	}
	return strings.Join(msgs, "\n")
}

// webserviceApp is an Application with one webservice component whose
// properties are props.
func webserviceApp(props string) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "big", Namespace: budgetNS},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
			Name: "web", Type: "webservice", Properties: &runtime.RawExtension{Raw: []byte(props)},
		}}},
	}
}

// volumesProps is webservice properties mounting n emptyDir volumes.
func volumesProps(n int) string {
	var b strings.Builder
	b.WriteString(`{"image":"nginx","volumeMounts":{"emptyDir":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"v%d","mountPath":"/m/%d"}`, i, i)
	}
	b.WriteString(`]}}`)
	return b.String()
}

// paddedProps is webservice properties of exactly size bytes.
func paddedProps(t *testing.T, size int) string {
	t.Helper()
	const head, tail = `{"image":"nginx","cmd":["`, `"]}`
	pad := size - len(head) - len(tail)
	require.Positive(t, pad)
	return head + strings.Repeat("x", pad) + tail
}

// manyComponentsApp is an Application with n webservices, each with env
// environment variables.
func manyComponentsApp(n, env int) *v1beta1.Application {
	app := webserviceApp(`{}`)
	app.Spec.Components = nil
	for i := 0; i < n; i++ {
		var b strings.Builder
		fmt.Fprintf(&b, `{"image":"registry.example.com/team/service-%d:1.2.3","env":[`, i)
		for j := 0; j < env; j++ {
			if j > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"name":"SETTING_%d","value":"value-of-setting-%d-for-service-%d"}`, j, j, i)
		}
		b.WriteString(`]}`)
		app.Spec.Components = append(app.Spec.Components, common.ApplicationComponent{
			Name: fmt.Sprintf("svc-%d", i), Type: "webservice", Properties: &runtime.RawExtension{Raw: []byte(b.String())},
		})
	}
	return app
}

func TestValidateComponentsBoundsLargeApplications(t *testing.T) {
	// The in-process render uses the default CUE compiler; this one lists no
	// external packages from a cluster.
	cuex.DefaultCompiler.Set(cuex.NewCompilerWithDefaultInternalPackages())
	h := budgetHandler(budgetShippedDefinition(t, "webservice"))

	for budget, limits := range map[string]subproc.Limits{"test budget": guardtest.Budget, "default budget": {}} {
		t.Run("20000 volumes are refused within the webhook timeout, "+budget, func(t *testing.T) {
			guardtest.Enable(t)
			subproc.SetDefaultLimits(limits)
			app := webserviceApp(volumesProps(20000))
			start := time.Now()
			msg := budgetComponentErrors(h, app)
			elapsed := time.Since(start)
			require.Contains(t, msg, guardtest.Denial)
			// It speaks of the Application, not of a template, and says
			// what to raise.
			require.Contains(t, msg, fmt.Sprintf("rendering the Application's components with their properties (%d KiB) exceeded the admission",
				(webhookutils.ApplicationEvalInputSize(app)+1023)/1024))
			require.Regexp(t, `raise --admission-eval-(timeout|memory)`, msg)
			require.NotContains(t, msg, "template evaluation")
			// Well under the API server's 10s webhook timeout.
			require.Less(t, elapsed, subproc.DefaultLimits().Timeout+2*time.Second, "refused after %s", elapsed)
		})
	}

	t.Run("a normal Application spawns no child", func(t *testing.T) {
		guardtest.Enable(t)
		before := subproc.Spawns()
		require.Empty(t, budgetComponentErrors(h, webserviceApp(volumesProps(3))))
		require.Equal(t, before, subproc.Spawns())
	})

	// Every render's context carries the labels and annotations, so 16k
	// labels (1.3MB) with small properties are rendered in the child first,
	// not in-process unmeasured: 30 such dry-runs at once all timed out.
	t.Run("a metadata-heavy Application is sent to the child", func(t *testing.T) {
		guardtest.Enable(t)
		app := webserviceApp(volumesProps(3))
		app.Labels = map[string]string{}
		for i := 0; i < 16000; i++ {
			app.Labels[fmt.Sprintf("example.com/label-%05d", i)] = strings.Repeat("v", 57)
		}
		require.Less(t, webhookutils.ApplicationEvalInputSize(app), webhookutils.DefaultApplicationEvalThreshold)
		before := subproc.Spawns()
		msg := budgetComponentErrors(h, app)
		require.Equal(t, before+1, subproc.Spawns(), "a metadata-heavy Application was rendered in-process unmeasured")
		if msg != "" {
			// Refused for its budget, naming the metadata.
			require.Contains(t, msg, guardtest.Denial)
			require.Contains(t, msg, "labels and annotations")
		}
	})

	t.Run("at the threshold stays in-process, one byte over is bounded", func(t *testing.T) {
		guardtest.Enable(t)
		at := webserviceApp(paddedProps(t, webhookutils.DefaultApplicationEvalThreshold))
		require.Equal(t, webhookutils.DefaultApplicationEvalThreshold, webhookutils.ApplicationEvalInputSize(at))
		before := subproc.Spawns()
		require.Empty(t, budgetComponentErrors(h, at))
		require.Equal(t, before, subproc.Spawns(), "an Application at the threshold was sent to the child")

		over := webserviceApp(paddedProps(t, webhookutils.DefaultApplicationEvalThreshold+1))
		before = subproc.Spawns()
		require.Empty(t, budgetComponentErrors(h, over))
		require.Equal(t, before+1, subproc.Spawns(), "an Application over the threshold was not sent to the child")
	})

	// Under the default budget, as vela-core runs it.
	t.Run("large but benign Applications are admitted", func(t *testing.T) {
		guardtest.Enable(t)
		subproc.SetDefaultLimits(subproc.Limits{})
		for name, app := range map[string]*v1beta1.Application{
			"one webservice with 1900 volumes": webserviceApp(volumesProps(1900)),
			"40 webservices with 100 env vars": manyComponentsApp(40, 100),
		} {
			t.Run(name, func(t *testing.T) {
				size := webhookutils.ApplicationEvalInputSize(app)
				require.Greater(t, size, webhookutils.DefaultApplicationEvalThreshold)
				before := subproc.Spawns()
				start := time.Now()
				require.Empty(t, budgetComponentErrors(h, app))
				withChild := time.Since(start)
				require.Equal(t, before+1, subproc.Spawns())

				prev := subproc.SetEnabled(false)
				t.Cleanup(func() { subproc.SetEnabled(prev) })
				start = time.Now()
				require.Empty(t, budgetComponentErrors(h, app))
				inProcess := time.Since(start)
				subproc.SetEnabled(prev)
				t.Logf("%d-byte Application: %s with the bounded child, %s in-process only (guard adds at most %s)",
					size, withChild, inProcess, withChild-inProcess)
			})
		}
	})
}

// The child renders without resolving provider functions: a definition that
// calls vela/http is called once per admission, by the in-process render as
// before, never by the child.
func TestGuardApplicationChildCallsNoProvider(t *testing.T) {
	cuex.DefaultCompiler.Set(cuex.NewCompilerWithDefaultInternalPackages())
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	def := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "calls-http", Namespace: oam.SystemDefinitionNamespace},
		Spec: v1beta1.ComponentDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: `
import "vela/http"
req: http.#Do & {$params: url: "` + srv.URL + `"}
output: {apiVersion: "v1", kind: "ConfigMap", data: {n: "\(len(parameter.cmd))"}}
parameter: cmd: [...string]
`}}},
	}
	h := budgetHandler(def)
	app := webserviceApp(paddedProps(t, webhookutils.DefaultApplicationEvalThreshold+1))
	app.Spec.Components[0].Type = "calls-http"

	guardtest.Enable(t)
	before := subproc.Spawns()
	_ = budgetComponentErrors(h, app)
	require.Equal(t, before+1, subproc.Spawns(), "the Application was not sent to the child")
	// Component templates compile without vela/http, so the call is made
	// neither in-process nor in the child.
	require.Zero(t, hits.Load(), "want no provider call, in-process or from the child")
}

// Every component's render context carries the whole Application's components
// (context.components), so rendering n components costs about n times the
// Application's size, and the bounded child must carry them too: without
// them the child rendered a 200-component Application quickly and admitted
// it, and vela-core then spent about 27s on it in-process.
func TestManyComponentsAreBounded(t *testing.T) {
	cuex.DefaultCompiler.Set(cuex.NewCompilerWithDefaultInternalPackages())
	h := budgetHandler(budgetShippedDefinition(t, "webservice"))

	t.Run("200 webservices with 100 env vars are refused within the webhook timeout", func(t *testing.T) {
		guardtest.Enable(t)
		app := manyComponentsApp(200, 100)
		start := time.Now()
		msg := budgetComponentErrors(h, app)
		elapsed := time.Since(start)
		t.Logf("%d-byte Application with 200 components: %s", webhookutils.ApplicationEvalInputSize(app), elapsed)
		require.Contains(t, msg, guardtest.Denial)
		require.Less(t, elapsed, guardtest.Prompt, "refused after %s", elapsed)
	})

	// Components without properties weigh nothing as parameters, but each
	// one's render carries all of them: 1000 took 18s in-process, under the
	// threshold and so never measured by the child.
	t.Run("1000 small components are sent to the child and refused within the webhook timeout", func(t *testing.T) {
		guardtest.Enable(t)
		app := manyComponentsApp(1000, 0)
		require.Less(t, webhookutils.ApplicationEvalInputSize(app), webhookutils.DefaultApplicationEvalThreshold, "the parameters alone are under the threshold")
		before := subproc.Spawns()
		start := time.Now()
		msg := budgetComponentErrors(h, app)
		elapsed := time.Since(start)
		require.Equal(t, before+1, subproc.Spawns(), "not sent to the child")
		require.Contains(t, msg, guardtest.Denial)
		require.Less(t, elapsed, guardtest.Prompt, "refused after %s", elapsed)
	})

	// Under the default budget, as vela-core runs it.
	t.Run("a 40-component Application is sent to the child, its cost logged against the in-process render", func(t *testing.T) {
		guardtest.Enable(t)
		subproc.SetDefaultLimits(subproc.Limits{})
		// Another test admits the same Application, and a remembered pass
		// would spawn nothing.
		subproc.ForgetResultsForTest()
		app := manyComponentsApp(40, 100)
		before := subproc.Spawns()
		start := time.Now()
		require.Empty(t, budgetComponentErrors(h, app))
		withChild := time.Since(start)
		require.Equal(t, before+1, subproc.Spawns())

		prev := subproc.SetEnabled(false)
		t.Cleanup(func() { subproc.SetEnabled(prev) })
		start = time.Now()
		require.Empty(t, budgetComponentErrors(h, app))
		inProcess := time.Since(start)
		subproc.SetEnabled(prev)
		t.Logf("%d-byte Application with 40 components: %s with the bounded child, %s in-process only, so the child took about %s",
			webhookutils.ApplicationEvalInputSize(app), withChild, inProcess, withChild-inProcess)
	})
}
