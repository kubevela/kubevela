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

package appkeeper

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	apicommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Dependency-ordered GC asked for a component's dependents once per
// managed resource, and each answer planned every component's expressions
// again: M*N plans for M resources and N components.
func TestApplicationDependentsPlansEachComponentOnce(t *testing.T) {
	before := map[string]bool{
		string(features.EnableCelExpressions):      utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableCelExpressions),
		string(features.RequireCelExpressionOptIn): utilfeature.DefaultMutableFeatureGate.Enabled(features.RequireCelExpressionOptIn),
	}
	require.NoError(t, utilfeature.DefaultMutableFeatureGate.SetFromMap(map[string]bool{
		string(features.EnableCelExpressions): true, string(features.RequireCelExpressionOptIn): true}))
	t.Cleanup(func() { require.NoError(t, utilfeature.DefaultMutableFeatureGate.SetFromMap(before)) })

	calls := 0
	orig := effectiveDependsOn
	effectiveDependsOn = func(comp apicommon.ApplicationComponent, annotations map[string]string) []string {
		calls++
		return orig(comp, annotations)
	}
	t.Cleanup(func() { effectiveDependsOn = orig })

	const n, m = 30, 200
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{oam.AnnotationCelExpressions: "true"}}}
	app.Spec.Components = append(app.Spec.Components, apicommon.ApplicationComponent{Name: "c0"})
	for i := 1; i < n; i++ {
		app.Spec.Components = append(app.Spec.Components, apicommon.ApplicationComponent{
			Name:       fmt.Sprintf("c%d", i),
			Properties: &runtime.RawExtension{Raw: []byte(fmt.Sprintf(`{"host":"$(component.c%d.output.status.endpoint)"}`, i-1))},
		})
	}
	dependents := applicationDependents(app)
	for i := 0; i < m; i++ {
		comp := fmt.Sprintf("c%d", i%n)
		want := []string{}
		if i%n < n-1 {
			want = []string{fmt.Sprintf("c%d", i%n+1)}
		}
		require.Equal(t, want, dependents(comp))
	}
	require.Equal(t, n, calls, "each component is planned once for the keeper, not once per resource")
}

// The memo was indexed by the components' positions when it was built, so a
// keeper whose Application's components then changed answered for whichever
// component now sat at an index, or panicked past the end.
func TestApplicationDependentsMemoFollowsComponentNames(t *testing.T) {
	enableExpressions(t)
	reads := func(name, producer string) apicommon.ApplicationComponent {
		return apicommon.ApplicationComponent{
			Name:       name,
			Properties: &runtime.RawExtension{Raw: []byte(fmt.Sprintf(`{"host":"$(component.%s.output.status.endpoint)"}`, producer))},
		}
	}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{oam.AnnotationCelExpressions: "true"}}}
	app.Spec.Components = []apicommon.ApplicationComponent{{Name: "a"}, reads("b", "a"), {Name: "c"}}
	dependents := applicationDependents(app)
	require.Equal(t, []string{"b"}, dependents("a"))
	require.Equal(t, []string{}, dependents("c"))

	// Reordered: b's reads stay b's.
	app.Spec.Components = []apicommon.ApplicationComponent{{Name: "c"}, {Name: "a"}, reads("b", "a")}
	require.Equal(t, []string{"b"}, dependents("a"))
	require.Equal(t, []string{}, dependents("c"))

	// Grown past the memo's length: no panic, and the new component is read.
	app.Spec.Components = append(app.Spec.Components, reads("d", "c"))
	require.NotPanics(t, func() { dependents("c") })
	require.Equal(t, []string{"d"}, dependents("c"))
}

// Whether expressions are enabled decides what a component reads, so flipping
// the annotation is answered afresh, and flipping it back reuses the first plan.
func TestApplicationDependentsMemoFollowsExpressionsEnabled(t *testing.T) {
	enableExpressions(t)
	calls := 0
	orig := effectiveDependsOn
	effectiveDependsOn = func(comp apicommon.ApplicationComponent, annotations map[string]string) []string {
		calls++
		return orig(comp, annotations)
	}
	t.Cleanup(func() { effectiveDependsOn = orig })

	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{oam.AnnotationCelExpressions: "true"}}}
	app.Spec.Components = []apicommon.ApplicationComponent{{Name: "a"}, {
		Name:       "b",
		Properties: &runtime.RawExtension{Raw: []byte(`{"host":"$(component.a.output.status.endpoint)"}`)},
	}}
	dependents := applicationDependents(app)
	require.Equal(t, []string{"b"}, dependents("a"))
	require.Equal(t, 1, calls, "b is planned; a, the one asked about, need not be")

	app.Annotations[oam.AnnotationCelExpressions] = "false"
	require.Equal(t, []string{}, dependents("a"), "with expressions off, b reads nothing")
	require.Equal(t, 2, calls)

	app.Annotations[oam.AnnotationCelExpressions] = "true"
	require.Equal(t, []string{"b"}, dependents("a"))
	require.Equal(t, 2, calls, "the first plan is reused")
}

func enableExpressions(t *testing.T) {
	t.Helper()
	before := map[string]bool{
		string(features.EnableCelExpressions):      utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableCelExpressions),
		string(features.RequireCelExpressionOptIn): utilfeature.DefaultMutableFeatureGate.Enabled(features.RequireCelExpressionOptIn),
	}
	require.NoError(t, utilfeature.DefaultMutableFeatureGate.SetFromMap(map[string]bool{
		string(features.EnableCelExpressions): true, string(features.RequireCelExpressionOptIn): true}))
	t.Cleanup(func() { require.NoError(t, utilfeature.DefaultMutableFeatureGate.SetFromMap(before)) })
}
