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
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/schema"
)

// Every each.* read re-decoded forEach.items and re-inferred its
// schema; a loop's items are inferred once per admission however many reads.
func TestLoopItemsAreInferredOncePerAdmission(t *testing.T) {
	calls := 0
	orig := parseLoopItems
	parseLoopItems = func(ctx context.Context, items []byte) schema.LoopItems {
		calls++
		return orig(ctx, items)
	}
	t.Cleanup(func() { parseLoopItems = orig })

	var props strings.Builder
	props.WriteString(`{"text":"hi"`)
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&props, `,"r%d":"$(each.item.region)"`, i)
	}
	props.WriteString(`}`)
	step := func(name string) wfv1alpha1.WorkflowStep {
		return wfv1alpha1.WorkflowStep{
			WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: name, Type: "notify", Properties: rawJSON(props.String())},
			ForEach:          &wfv1alpha1.ForEach{Items: &apiextensionsv1.JSON{Raw: []byte(`[{"region":"eu"},{"region":"us"}]`)}},
		}
	}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec: v1beta1.ApplicationSpec{Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{step("a"), step("b")}}}}
	cli := fake.NewClientBuilder().WithScheme(readKindsScheme()).WithRuntimeObjects(readKindsDefinitions()...).Build()
	_ = (&ValidatingHandler{Client: cli}).ValidateSources(context.Background(), app)
	require.Equal(t, 1, calls, "two steps with the same items and 400 reads infer them once")
}

// loopApp is an Application whose steps each loop over their own items and read each.item.
func loopApp(items ...string) *v1beta1.Application {
	var steps []wfv1alpha1.WorkflowStep
	for i, it := range items {
		steps = append(steps, wfv1alpha1.WorkflowStep{
			WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: fmt.Sprintf("s%d", i), Type: "notify", Properties: rawJSON(`{"text":"$(each.item.region)"}`)},
			ForEach:          &wfv1alpha1.ForEach{Items: &apiextensionsv1.JSON{Raw: []byte(it)}},
		})
	}
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec: v1beta1.ApplicationSpec{Workflow: &v1beta1.Workflow{Steps: steps}}}
}

// Inferring a loop's items stops with the admission request. The engine's
// type-check callbacks carry no context, so the typing pass holds the request's and infers no
// more items once it is done.
func TestLoopItemsInferenceStopsWithTheRequest(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(readKindsScheme()).WithRuntimeObjects(readKindsDefinitions()...).Build()
	count := func(t *testing.T, onCall func()) *int {
		calls := 0
		orig := parseLoopItems
		parseLoopItems = func(ctx context.Context, items []byte) schema.LoopItems {
			calls++
			onCall()
			return orig(ctx, items)
		}
		t.Cleanup(func() { parseLoopItems = orig })
		return &calls
	}

	t.Run("a cancelled request infers nothing", func(t *testing.T) {
		calls := count(t, func() {})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = (&ValidatingHandler{Client: cli}).ValidateSources(ctx, loopApp(`[{"region":"eu"}]`))
		require.Zero(t, *calls)
	})

	t.Run("cancelling mid-request stops inferring the next loop's items", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := count(t, cancel)
		_ = (&ValidatingHandler{Client: cli}).ValidateSources(ctx, loopApp(`[{"region":"eu"}]`, `[{"region":"us"}]`, `[{"region":"ap"}]`))
		require.Equal(t, 1, *calls)
	})

	t.Run("a cancelled context stops ParseLoopItemsContext", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		li := schema.ParseLoopItemsContext(ctx, []byte(`[{"region":"eu"}]`))
		require.Nil(t, li.Kind(nil), "cancelled items are untyped, as a computed list is")
	})
}

// The loop schemas one admission keeps share a node budget: each inferred node holds about a
// kilobyte of schema, so past schema.MaxLoopItemNodesPerRequest further loops are left untyped
// without being read, while the first ones keep their types.
func TestLoopItemsShareOneNodeBudgetPerAdmission(t *testing.T) {
	var typed []bool
	orig := parseLoopItems
	parseLoopItems = func(ctx context.Context, items []byte) schema.LoopItems {
		li := orig(ctx, items)
		typed = append(typed, li.Kind(nil) != nil)
		return li
	}
	t.Cleanup(func() { parseLoopItems = orig })

	const loops, keys = 12, 4990
	items := make([]string, loops)
	for i := range items {
		var b strings.Builder
		fmt.Fprintf(&b, `[{"region":"eu","loop":%d`, i)
		for k := 0; k < keys; k++ {
			fmt.Fprintf(&b, `,"k%d":"v"`, k)
		}
		b.WriteString(`}]`)
		items[i] = b.String()
	}
	cli := fake.NewClientBuilder().WithScheme(readKindsScheme()).WithRuntimeObjects(readKindsDefinitions()...).Build()
	_ = (&ValidatingHandler{Client: cli}).ValidateSources(context.Background(), loopApp(items...))

	perLoop := 2 + 2*(keys+2)
	require.NotEmpty(t, typed)
	require.True(t, typed[0], "the first loop is typed")
	require.LessOrEqual(t, len(typed), schema.MaxLoopItemNodesPerRequest/perLoop+1, "loops past the budget are not inferred")
	require.Less(t, len(typed), loops)
}
