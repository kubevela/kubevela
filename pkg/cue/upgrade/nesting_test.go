/*
 Copyright 2026. The KubeVela Authors.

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

package upgrade

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"
)

// A stored template nested too deeply, written while admission was not checking, is never
// parsed: the controller renders a template that fails with the reason instead of crashing.
func TestATemplateNestedTooDeeplyIsNeverParsed(t *testing.T) {
	deep := "output: " + strings.Repeat("[", nesting.MaxDepth+1)

	got, upgraded := EnsureCueVersionCompatibility(deep, "poisoned", ComponentKind, TemplateAreaMain)
	require.False(t, upgraded)
	v := cuecontext.New().CompileString(got)
	require.ErrorContains(t, v.Validate(), "poisoned: CUE is nested deeper than 1000 levels")

	_, err := Upgrade(deep)
	require.ErrorContains(t, err, "nested deeper than 1000 levels")
	_, _, err = RequiresUpgrade(deep)
	require.ErrorContains(t, err, "nested deeper than 1000 levels")

	fine := "output: {a: [1]}"
	got, _ = EnsureCueVersionCompatibility(fine, "fine", ComponentKind, TemplateAreaMain)
	require.Contains(t, got, "output")
}

// A template that interpolates a struct literal, as the oam-library's postgres and redshift
// definitions do, renders as written however long the rest of it is.
func TestATemplateInterpolatingAStructIsNotRefused(t *testing.T) {
	src := `_leftPadHour: {hour: int, result: "\(hour)"}
parameter: backupHour: *1 | int
window: "\({_leftPadHour & {hour: parameter.backupHour}}.result):00-\({_leftPadHour & {hour: parameter.backupHour + 1}}.result):00"
` + strings.Repeat("output: x: [1, {y: (2 + -3) * 4}]\n", 600)
	got, _ := EnsureCueVersionCompatibility(src, "redshift", ComponentKind, TemplateAreaMain)
	require.NotContains(t, got, "& false")
	v := cuecontext.New().CompileString(got)
	require.NoError(t, v.Err())
	w, err := v.LookupPath(cue.ParsePath("window")).String()
	require.NoError(t, err)
	require.Equal(t, "1:00-2:00", w)
}

// A template's check is remembered, so a render does not scan the same template on every
// reconcile; what is remembered is bounded, and a refusal is remembered as one.
func TestATemplateCheckIsRememberedBounded(t *testing.T) {
	deep := "output: " + strings.Repeat("[", nesting.MaxDepth+1)
	for i := 0; i < 2; i++ {
		got, _ := EnsureCueVersionCompatibility(deep, "poisoned", ComponentKind, TemplateAreaMain)
		require.Contains(t, got, "nested deeper than 1000 levels")
		got, _ = EnsureCueVersionCompatibility("output: {a: [1]}", "fine", ComponentKind, TemplateAreaMain)
		require.Contains(t, got, "output")
	}
	padding := strings.Repeat(" ", nesting.MaxDepth)
	for i := 0; i < maxCheckedTemplates+10; i++ {
		require.NoError(t, checkNesting(fmt.Sprintf("output: %d%s", i, padding)))
		checkedTemplates.Lock()
		size := len(checkedTemplates.results)
		checkedTemplates.Unlock()
		require.LessOrEqual(t, size, maxCheckedTemplates)
	}
	require.Error(t, checkNesting(deep), "a template forgotten is checked again")
}

// A template no longer than the limit, which Check accepts without reading, is neither hashed nor
// remembered, so short templates do not crowd out the ones worth remembering.
func TestAShortTemplateIsNotRemembered(t *testing.T) {
	checkedTemplates.Lock()
	clear(checkedTemplates.results)
	checkedTemplates.Unlock()
	require.NoError(t, checkNesting("output: {a: [1]}"))
	require.NoError(t, checkNesting(strings.Repeat("[", nesting.MaxDepth)))
	checkedTemplates.Lock()
	size := len(checkedTemplates.results)
	checkedTemplates.Unlock()
	require.Zero(t, size)
	require.NoError(t, checkNesting("output: 1"+strings.Repeat(" ", nesting.MaxDepth)))
	checkedTemplates.Lock()
	size = len(checkedTemplates.results)
	checkedTemplates.Unlock()
	require.Equal(t, 1, size)
}

// shippedTemplate is a real component template, to measure what checking costs a render.
func shippedTemplate(b *testing.B) string {
	src, err := os.ReadFile("../../../vela-templates/definitions/internal/component/webservice.cue")
	require.NoError(b, err)
	return string(src)
}

func BenchmarkEnsureCueVersionCompatibility(b *testing.B) {
	src := shippedTemplate(b)
	b.SetBytes(int64(len(src)))
	for i := 0; i < b.N; i++ {
		EnsureCueVersionCompatibility(src, "webservice", ComponentKind, TemplateAreaMain)
	}
}

func BenchmarkNestingCheck(b *testing.B) {
	src := shippedTemplate(b)
	b.SetBytes(int64(len(src)))
	for i := 0; i < b.N; i++ {
		_ = nesting.Check(src, nesting.MaxDepth)
	}
}

func BenchmarkNestingCheckShortField(b *testing.B) {
	for i := 0; i < b.N; i++ {
		_ = nesting.CheckField("parameter key", "spec.template.metadata.labels")
	}
}
