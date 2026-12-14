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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// faultyBlob is properties of n expressions that do not compile.
func faultyBlob(n int) []byte {
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"f%d":"$(context.)"`, i)
	}
	b.WriteByte('}')
	return []byte(b.String())
}

func faultyApp(blobs ...[]byte) *v1beta1.Application {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
	for i, raw := range blobs {
		app.Spec.Components = append(app.Spec.Components, common.ApplicationComponent{
			Name: fmt.Sprintf("c%d", i), Type: "webservice", Properties: &runtime.RawExtension{Raw: raw}})
	}
	return app
}

// Each fault was reported with a private copy of the whole blob,
// so N faults in a blob of S bytes pinned N*S bytes.
func TestExpressionFaultsAreBounded(t *testing.T) {
	t.Run("one blob of many faults", func(t *testing.T) {
		raw := faultyBlob(5000)
		errs := (&ValidatingHandler{}).ValidateSources(context.Background(), faultyApp(raw))
		require.LessOrEqual(t, len(errs), maxFaultsPerBlob+1)
		require.Contains(t, errs.ToAggregate().Error(), fmt.Sprintf("and %d more", 5000-maxFaultsPerBlob))
		total := 0
		for _, e := range errs {
			if s, ok := e.BadValue.(string); ok {
				require.LessOrEqual(t, len(s), maxBadValueBytes+len(truncatedSuffix))
				total += len(s)
			}
		}
		require.Less(t, total, len(raw), "the faults must not each carry the blob")
		require.Less(t, len(errs.ToAggregate().Error()), 64<<10, "the response stays bounded")
	})

	t.Run("many blobs of many faults", func(t *testing.T) {
		blobs := make([][]byte, 100)
		for i := range blobs {
			blobs[i] = faultyBlob(50)
		}
		errs := (&ValidatingHandler{}).ValidateSources(context.Background(), faultyApp(blobs...))
		require.LessOrEqual(t, len(errs), maxFaultsPerApplication+1)
		require.Contains(t, errs.ToAggregate().Error(), "more expression faults")
	})

	t.Run("a single fault names its expression", func(t *testing.T) {
		errs := (&ValidatingHandler{}).ValidateSources(context.Background(), faultyApp([]byte(`{"a":"x","b":"$(context.)"}`)))
		require.Len(t, errs, 1)
		require.Equal(t, "spec.components[0].properties.b", errs[0].Field)
		require.Equal(t, "$(context.)", errs[0].BadValue)
	})

	t.Run("a long expression is truncated", func(t *testing.T) {
		long := "$(context." + strings.Repeat("x", 4096) + ".)"
		errs := (&ValidatingHandler{}).ValidateSources(context.Background(), faultyApp([]byte(fmt.Sprintf(`{"b":%q}`, long))))
		require.Len(t, errs, 1)
		s, _ := errs[0].BadValue.(string)
		require.True(t, strings.HasSuffix(s, truncatedSuffix), s)
		require.LessOrEqual(t, len(s), maxBadValueBytes+len(truncatedSuffix))
	})
}

// moreErrors counts the closing errors that count faults past a cap.
func moreErrors(errs field.ErrorList) int {
	n := 0
	for _, e := range errs {
		if strings.Contains(e.Detail, "more expression faults") {
			n++
		}
	}
	return n
}

// The caps are exact: as many faults as a cap are all reported, one more is counted.
func TestExpressionFaultCapBoundaries(t *testing.T) {
	validate := func(blobs ...[]byte) field.ErrorList {
		return (&ValidatingHandler{}).ValidateSources(context.Background(), faultyApp(blobs...))
	}
	errs := validate(faultyBlob(maxFaultsPerBlob))
	require.Len(t, errs, maxFaultsPerBlob)
	require.Zero(t, moreErrors(errs))

	errs = validate(faultyBlob(maxFaultsPerBlob + 1))
	require.Len(t, errs, maxFaultsPerBlob+1)
	require.Equal(t, 1, moreErrors(errs))
	require.Contains(t, errs[len(errs)-1].Detail, "and 1 more expression faults")

	full := make([][]byte, maxFaultsPerApplication/maxFaultsPerBlob)
	for i := range full {
		full[i] = faultyBlob(maxFaultsPerBlob)
	}
	errs = validate(full...)
	require.Len(t, errs, maxFaultsPerApplication)
	require.Zero(t, moreErrors(errs))

	errs = validate(append(full, faultyBlob(1))...)
	require.Len(t, errs, maxFaultsPerApplication+1)
	require.Contains(t, errs[len(errs)-1].Detail, "and 1 more expression faults")
}

// The typing passes are capped as the syntax pass is: a blob of many expressions of the wrong
// type, or a source of many properties its definition does not declare, reports at most the cap.
func TestTypingFaultsAreCapped(t *testing.T) {
	const n = 300
	fields, props, sourceProps := make([]string, n), make([]string, n), make([]string, n)
	for i := range fields {
		fields[i] = fmt.Sprintf("f%d: int", i)
		props[i] = fmt.Sprintf(`"f%d":"$(context.name)"`, i)
		sourceProps[i] = fmt.Sprintf(`"p%d":1`, i)
	}
	cue := func(template string) *common.Schematic {
		return &common.Schematic{CUE: &common.CUE{Template: template}}
	}
	cli := fake.NewClientBuilder().WithScheme(readKindsScheme()).WithRuntimeObjects(
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "ints", Namespace: "vela-system"},
			Spec: v1beta1.ComponentDefinitionSpec{Schematic: cue("parameter: {\n" + strings.Join(fields, "\n") + "\n}\n")}},
		&v1beta1.SourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "bare", Namespace: "vela-system"},
			Spec: v1beta1.SourceDefinitionSpec{Schematic: cue(`output: {body: "x"}`)}},
	).Build()
	h := &ValidatingHandler{Client: cli}

	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
			{Name: "c", Type: "ints", Properties: rawJSON("{" + strings.Join(props, ",") + "}")}}}}
	errs := h.ValidateSources(context.Background(), app)
	require.Len(t, errs, maxFaultsPerBlob+1, "target types: %v", errs)
	require.Contains(t, errs[len(errs)-1].Detail, fmt.Sprintf("and %d more expression faults", n-maxFaultsPerBlob))

	app = &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec: v1beta1.ApplicationSpec{Sources: []v1beta1.ApplicationSource{
			{Name: "s", Type: "bare", Properties: rawJSON("{" + strings.Join(sourceProps, ",") + "}")}}}}
	errs = h.ValidateSources(context.Background(), app)
	require.Len(t, errs, maxFaultsPerBlob+1, "source inputs: %v", errs)
	require.Contains(t, errs[len(errs)-1].Detail, fmt.Sprintf("and %d more expression faults", n-maxFaultsPerBlob))
}

// mergeErrors numbers every error on its own line, as it always has.
func TestMergeErrorsFormat(t *testing.T) {
	errs := field.ErrorList{
		field.Invalid(field.NewPath("spec", "a"), "x", "bad a"),
		field.Required(field.NewPath("spec", "b"), "need b"),
	}
	want := ""
	for i, err := range errs {
		want += fmt.Sprintf("\n  %d) %q: %s.", i+1, err.Field, err.Detail)
	}
	require.Equal(t, want, mergeErrors(errs).Error())
	require.Equal(t, "", mergeErrors(nil).Error())
}

// undeclaredSourceBlob is properties of n reads of sources the Application does not declare:
// each compiles, and the source rules refuse it.
func undeclaredSourceBlob(n int) []byte {
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"f%d":"$(source.undeclared%d.x)"`, i, i)
	}
	b.WriteByte('}')
	return []byte(b.String())
}

// The source-rule pass shares the Application-wide cap the other passes have: 100 blobs of 50
// refused reads report at most maxFaultsPerApplication of them and one closing error.
func TestSourceRuleFaultsAreCappedPerApplication(t *testing.T) {
	blobs := make([][]byte, 100)
	for i := range blobs {
		blobs[i] = undeclaredSourceBlob(50)
	}
	cli := fake.NewClientBuilder().WithScheme(readKindsScheme()).WithRuntimeObjects(readKindsDefinitions()...).Build()
	errs := (&ValidatingHandler{Client: cli}).ValidateSources(context.Background(), faultyApp(blobs...))
	require.NotEmpty(t, errs)
	require.Contains(t, errs[0].Detail, "not declared in spec.sources")
	require.LessOrEqual(t, len(errs), maxFaultsPerApplication+1)
	require.Equal(t, 1, moreErrors(errs))
}

// A settled refusal past a blob's cap is still recorded as settled, so the type pass does not
// restate it in its own words: 30 refused reads in one blob report 20 and one closing error.
func TestSettledFaultsPastTheCapAreNotRestated(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(readKindsScheme()).WithRuntimeObjects(readKindsDefinitions()...).Build()
	errs := (&ValidatingHandler{Client: cli}).ValidateSources(context.Background(), faultyApp(undeclaredSourceBlob(30)))
	require.Len(t, errs, maxFaultsPerBlob+1, "%v", errs)
	require.Equal(t, 1, moreErrors(errs))
}

// A source of a SourceDefinition without parameters may give empty properties: an empty object
// supplies no property, while any property it does supply is still refused.
func TestEmptyPropertiesOfAParameterlessSourceAreAccepted(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(readKindsScheme()).WithRuntimeObjects(
		&v1beta1.SourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "bare", Namespace: "vela-system"},
			Spec: v1beta1.SourceDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: `output: {body: "x"}`}}}},
	).Build()
	h := &ValidatingHandler{Client: cli}
	validate := func(props string) field.ErrorList {
		return h.ValidateSources(context.Background(), &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
			Spec: v1beta1.ApplicationSpec{Sources: []v1beta1.ApplicationSource{{Name: "s", Type: "bare", Properties: rawJSON(props)}}}})
	}
	require.Empty(t, validate(`{}`))
	errs := validate(`{"a":{}}`)
	require.Len(t, errs, 1)
	require.Contains(t, errs[0].Detail, `declares no parameters, but property "a" was supplied`)
}
