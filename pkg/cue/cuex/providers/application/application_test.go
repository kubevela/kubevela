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
	"testing"
	"time"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/util/singleton"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

var created = metav1.NewTime(time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC))

func app(ns, name string, change ...func(*v1beta1.Application)) *v1beta1.Application {
	a := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Generation: 2, CreationTimestamp: created,
			Labels: map[string]string{"team": "payments"}, Annotations: map[string]string{oam.AnnotationPublishVersion: "v7"}},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "db", Type: "postgres"}}},
		Status: common.AppStatus{
			ObservedGeneration: 2, Phase: common.ApplicationRunning,
			LatestRevision: &common.Revision{Name: name + "-v3", Revision: 3},
			Services: []common.ApplicationComponentStatus{{Name: "db", Namespace: ns, Cluster: "local", Healthy: true, Message: "Ready:1/1",
				Traits: []common.ApplicationTraitStatus{{Type: "scaler", Healthy: true}}}},
			Workflow: &common.WorkflowStatus{Mode: "DAG", Phase: "succeeded", Finished: true,
				Steps: []workflowv1alpha1.WorkflowStepStatus{{
					StepStatus:     workflowv1alpha1.StepStatus{Name: "deliver", Type: "step-group", Phase: "succeeded"},
					SubStepsStatus: []workflowv1alpha1.StepStatus{{Name: "db", Type: "apply-component", Phase: "succeeded"}},
				}}},
		},
	}
	for _, c := range change {
		c(a)
	}
	return a
}

func revision(ns, appName, name string, succeeded bool) *v1beta1.ApplicationRevision {
	return &v1beta1.ApplicationRevision{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: created, Labels: map[string]string{oam.LabelAppName: appName}},
		Status:     v1beta1.ApplicationRevisionStatus{Succeeded: succeeded},
	}
}

func serve(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	require.NoError(t, authorizationv1.AddToScheme(scheme))
	old := singleton.KubeClient.Get()
	singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build())
	t.Cleanup(func() { singleton.KubeClient.Set(old) })
}

func TestMain(m *testing.M) {
	// serve puts back the client it replaces, so there must be one to read.
	singleton.KubeClient.Set(fake.NewClientBuilder().Build())
	m.Run()
}

func in(ns string) context.Context {
	return renderscope.WithAppNamespace(context.Background(), ns)
}

// run evaluates a template that imports vela/application, as a definition's is.
func run(ctx context.Context, src string) (cue.Value, error) {
	v, err := cuex.NewCompilerWithInternalPackages(Package).CompileString(ctx, "import \"vela/application\"\n"+src)
	if err != nil {
		return v, err
	}
	return v, v.Validate(cue.Concrete(true))
}

func str(t *testing.T, v cue.Value, path string) string {
	t.Helper()
	s, err := v.LookupPath(cue.ParsePath(path)).String()
	require.NoError(t, err, path)
	return s
}

func yes(t *testing.T, v cue.Value, path string) bool {
	t.Helper()
	b, err := v.LookupPath(cue.ParsePath(path)).Bool()
	require.NoError(t, err, path)
	return b
}

func TestGet(t *testing.T) {
	serve(t, interceptor.Funcs{}, app("team-a", "shop"))
	v, err := run(in("team-a"), `r: application.#Get & {$params: name: "shop"}`)
	require.NoError(t, err)
	require.True(t, yes(t, v, "r.$returns.found"))
	require.True(t, yes(t, v, "r.$returns.healthy"))
	require.False(t, yes(t, v, "r.$returns.stale"))
	for path, want := range map[string]string{
		"namespace": "team-a", "phase": "running", "revision": "shop-v3", "publishVersion": "v7", "createdAt": "2026-12-01T09:30:00Z",
		"labels.team": "payments", "components[0].type": "postgres", "services[0].cluster": "local", "services[0].message": "Ready:1/1",
		"services[0].traits[0].type": "scaler", "workflow.phase": "succeeded",
		"workflow.steps[0].name": "deliver", "workflow.steps[0].subSteps[0].type": "apply-component",
	} {
		require.Equal(t, want, str(t, v, "r.$returns."+path), path)
	}
}

func TestGetBeforeAnyStatus(t *testing.T) {
	serve(t, interceptor.Funcs{}, app("team-a", "new", func(a *v1beta1.Application) { a.Status = common.AppStatus{} }))
	v, err := run(in("team-a"), `r: application.#Get & {$params: name: "new"}`)
	require.NoError(t, err)
	require.True(t, yes(t, v, "r.$returns.stale"))
	require.False(t, yes(t, v, "r.$returns.healthy"))
	require.False(t, v.LookupPath(cue.ParsePath("r.$returns.workflow")).Exists())
}

func TestGetMissingIsAnAnswer(t *testing.T) {
	serve(t, interceptor.Funcs{})
	v, err := run(in("team-a"), "r: application.#Get & {$params: name: \"gone\"}\nwait: !r.$returns.healthy")
	require.NoError(t, err)
	require.False(t, yes(t, v, "r.$returns.found"))
	require.True(t, yes(t, v, "wait"))
}

func TestReadsAreConfinedToTheApplicationsNamespace(t *testing.T) {
	serve(t, interceptor.Funcs{}, app("team-b", "shop"), revision("team-b", "shop", "shop-v1", true))
	for _, call := range []string{
		`application.#Get & {$params: {name: "shop", namespace: "team-b"}}`,
		`application.#List & {$params: namespace: "team-b"}`,
		`application.#Revisions & {$params: {name: "shop", namespace: "team-b"}}`,
	} {
		_, err := run(in("team-a"), "r: "+call)
		require.ErrorContains(t, err, "team-b", call)
		_, err = run(in("team-b"), "r: "+call)
		require.NoError(t, err, call)
	}
}

func TestOutsideAnApplication(t *testing.T) {
	serve(t, interceptor.Funcs{}, app("team-a", "shop"))
	_, err := run(context.Background(), `r: application.#Get & {$params: name: "shop"}`)
	require.ErrorContains(t, err, "namespace is required")
	named := `r: application.#Get & {$params: {name: "shop", namespace: "team-a"}}`
	_, err = run(context.Background(), named)
	require.NoError(t, err, "the CLI runs views with the user's own credentials")
	renderscope.SetScopeRequired(true)
	t.Cleanup(func() { renderscope.SetScopeRequired(false) })
	_, err = run(context.Background(), named)
	require.ErrorContains(t, err, "outside an Application render", "vela-core refuses a read it cannot confine")
}

func TestList(t *testing.T) {
	other := app("team-a", "other", func(a *v1beta1.Application) { a.Labels = nil })
	serve(t, interceptor.Funcs{}, app("team-a", "web"), app("team-a", "api"), other, app("team-b", "elsewhere"))
	names := func(src string) (out []string) {
		v, err := run(in("team-a"), src+"\nnames: [for a in r.$returns.applications {a.name}]")
		require.NoError(t, err)
		require.NoError(t, v.LookupPath(cue.ParsePath("names")).Decode(&out))
		return out
	}
	require.Equal(t, []string{"api", "other", "web"}, names(`r: application.#List & {$params: {}}`))
	require.Equal(t, []string{"api", "web"}, names(`r: application.#List & {$params: labels: team: "payments"}`))
	require.Empty(t, names(`r: application.#List & {$params: labels: team: "nobody"}`))
}

func TestListRefusesAPartialAnswer(t *testing.T) {
	var limit, calls int64
	serve(t, interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
		limit = (&client.ListOptions{}).ApplyOptions(opts).Limit
		calls++
		l.SetContinue("more")
		return nil
	}})
	for _, call := range []string{`#List & {$params: {}}`, `#Revisions & {$params: name: "shop"}`} {
		calls = 0
		_, err := run(in("team-a"), "r: application."+call)
		require.ErrorContains(t, err, "more than 500")
		require.EqualValues(t, maxListItems, limit)
		require.EqualValues(t, 1, calls, "no further page is read")
	}
}

func TestRevisions(t *testing.T) {
	serve(t, interceptor.Funcs{}, revision("team-a", "shop", "shop-v10", false), revision("team-a", "shop", "shop-v9", true),
		revision("team-a", "shop-two", "shop-two-v1", true))
	v, err := run(in("team-a"), "r: application.#Revisions & {$params: name: \"shop\"}\ngood: [for r in r.$returns.revisions if r.succeeded {r.name}]")
	require.NoError(t, err)
	require.Equal(t, "shop-v9", str(t, v, "r.$returns.revisions[0].name"), "by number, not by name")
	require.Equal(t, "shop-v10", str(t, v, "r.$returns.revisions[1].name"))
	require.Equal(t, "shop-v9", str(t, v, "good[0]"))
	_, err = run(in("team-a"), `r: application.#Revisions & {$params: name: "gone"}`)
	require.NoError(t, err)
}

func TestReadsAreCharged(t *testing.T) {
	serve(t, interceptor.Funcs{}, app("team-a", "shop"), revision("team-a", "shop", "shop-v1", true))
	ctx := readbudget.WithReserver(in("team-a"), func(_ context.Context, n int64) error {
		require.Positive(t, n)
		return context.DeadlineExceeded
	})
	for _, call := range []string{`#Get & {$params: name: "shop"}`, `#List & {$params: {}}`, `#Revisions & {$params: name: "shop"}`} {
		_, err := run(ctx, "r: application."+call)
		require.ErrorContains(t, err, context.DeadlineExceeded.Error(), call)
	}
}

// The client reads as the controller, so under authentication the read is
// made only once the Application's user is found to be allowed it.
func TestUnderAuthenticationTheUserIsReviewed(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	var asked []authorizationv1.SubjectAccessReviewSpec
	allowed, reads := false, 0
	serve(t, interceptor.Funcs{
		Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
			sar := obj.(*authorizationv1.SubjectAccessReview)
			asked = append(asked, sar.Spec)
			sar.Status.Allowed = allowed
			return nil
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*v1beta1.Application); ok {
				reads++
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}, app("team-a", "shop"))
	call := `r: application.#Get & {$params: name: "shop"}`

	_, err := run(in("team-a"), call)
	require.ErrorContains(t, err, "no Application user")

	owner := app("team-a", "caller", func(a *v1beta1.Application) {
		a.Annotations = map[string]string{oam.AnnotationApplicationUsername: "jo"}
	})
	ctx := auth.WithApplicationIdentity(in("team-a"), owner)
	_, err = run(ctx, call)
	require.ErrorContains(t, err, "may not get applications")
	require.Zero(t, reads, "a refused read must not happen")
	last := asked[len(asked)-1]
	require.Equal(t, authorizationv1.ResourceAttributes{Verb: "get", Group: "core.oam.dev", Version: "v1beta1",
		Resource: "applications", Namespace: "team-a", Name: "shop"}, *last.ResourceAttributes)
	require.NotEmpty(t, last.User)

	allowed = true
	_, err = run(ctx, call)
	require.NoError(t, err)
	require.Equal(t, 1, reads)
}
