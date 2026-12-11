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

package nesting

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cuelang.org/go/cue/parser"
	"github.com/stretchr/testify/require"
)

func TestTheDeepestNestingIsMeasuredAsTheParserRecursesIt(t *testing.T) {
	for src, want := range map[string]int{
		``:                              0,
		`a: 1`:                          0,
		`a: {b: [1, (2)]}`:              3,
		`a: "{{{[[[((("`:                0,
		`a: """` + "\n{{{{\n" + `"""`:   0,
		`a: #"[[[["#`:                   0,
		"// {{{{\na: 1":                 0,
		`a: "x\(b + "\(c)")"`:           2,
		`a: "\([1])\({b: 2})"`:          2,
		`a: #"\#({x: [1]})"#`:           3,
		`a: [` + strings.Repeat("{", 5): 6,
		`a: [1]]]]` + `, b: {c: [d]}`:   2,
		`a: b: c: 1`:                    2,
		`a?: "b"!: 1`:                   1,
		`a: b: 1, c: d: 2`:              1,
		`a: b: {c: d: e: 1}`:            4,
		`a: [b: c: 1]`:                  2,
	} {
		require.Equal(t, want, Depth(src), "%q", src)
	}
}

// Closing brackets in strings cannot hide real nesting: strings are skipped, not counted.
func TestStringsCannotHideNesting(t *testing.T) {
	src := "a: " + strings.Repeat(`["]]]]",`, 2000)
	require.Equal(t, 2000, Depth(src))
}

// A chain of labels nests a struct per label without a brace, and the parser recurses through
// each: a long enough chain overflows the stack as surely as brackets do.
func TestALabelChainIsNesting(t *testing.T) {
	chain := strings.Repeat("a: ", 2_000_000) + "1"
	require.ErrorContains(t, Check(chain, MaxDepth), "nested deeper than 1000 levels")
	require.NoError(t, Check(strings.Repeat("a: ", MaxDepth)+"1", MaxDepth))
}

func TestTooDeepIsRefusedBeforeCUEParsesIt(t *testing.T) {
	poc := "package main\noutput: {\n" + strings.Repeat("[", 374907)
	err := Check(poc, MaxDepth)
	require.ErrorContains(t, err, "nested deeper than 1000 levels")

	ok := "a: " + strings.Repeat("[", MaxDepth-1) + strings.Repeat("]", MaxDepth-1)
	require.NoError(t, Check(ok, MaxDepth))
	_, err = parser.ParseFile("ok.cue", ok)
	require.NoError(t, err, "anything Check lets through, CUE parses without trouble")
}

// The limit leaves real definitions far behind it.
func TestShippedDefinitionsAreFarBelowTheLimit(t *testing.T) {
	deepest, where, longest, longestWhere := 0, "", 0, ""
	require.NoError(t, filepath.WalkDir("../../../vela-templates/definitions", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".cue") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if n := Depth(string(src)); n > deepest {
			deepest, where = n, path
		}
		if _, n := measure(string(src), -1, -1); n > longest {
			longest, longestWhere = n, path
		}
		return nil
	}))
	t.Logf("deepest shipped definition: %d levels (%s); longest chain: %d (%s)", deepest, where, longest, longestWhere)
	require.Positive(t, deepest)
	require.Less(t, deepest, MaxDepth/10, where)
	require.Less(t, longest, MaxDepth*chainFactor/10, longestWhere)
}

// Every string an object carries is checked, so a template in any field is covered, and the
// refusal names the field.
func TestEveryStringOfAnObjectIsChecked(t *testing.T) {
	deep := strings.Repeat("{", MaxDepth+1)
	obj := map[string]interface{}{"spec": map[string]interface{}{
		"schematic": map[string]interface{}{"cue": map[string]interface{}{"template": "output: {}"}},
		"status":    map[string]interface{}{"healthPolicy": deep},
		"list":      []interface{}{"a", map[string]interface{}{"x": "b"}},
	}}
	raw, err := json.Marshal(obj)
	require.NoError(t, err)
	err = CheckJSONStrings(raw, MaxDepth)
	require.ErrorContains(t, err, "spec.status.healthPolicy")
	require.ErrorContains(t, err, "nested deeper than 1000 levels")

	obj["spec"].(map[string]interface{})["status"] = map[string]interface{}{"healthPolicy": "isHealth: true"}
	raw, err = json.Marshal(obj)
	require.NoError(t, err)
	require.NoError(t, CheckJSONStrings(raw, MaxDepth))
}

func TestAnUndecodableDocumentIsLeftToItsDecoder(t *testing.T) {
	require.NoError(t, CheckJSONStrings([]byte("{not json"), MaxDepth))
}

// A prefix operator applies to the operand after it, and the parser recurses once per operator,
// so a run of them nests as deeply as brackets do.
func TestUnaryOperatorsAreNesting(t *testing.T) {
	for src, want := range map[string]int{
		`a: !!!!true`:      4,
		`a: -1`:            1,
		`a: 1 - -1`:        1,
		`a: >=0 & <=10`:    1,
		`a: *"x" | "y"`:    1,
		`a!: 1`:            0,
		`a?: !b`:           1,
		`a: [!x, -y]`:      2,
		`a: !(!(!b))`:      5,
		`a: "\(!x)"`:       2,
		`if !a.b { c: 1 }`: 1,
	} {
		require.Equal(t, want, Depth(src), "%q", src)
	}
	require.ErrorContains(t, Check("a: "+strings.Repeat("!", MaxDepth+1)+"true", MaxDepth), "nested deeper than 1000 levels")
	require.ErrorContains(t, Check("a: "+strings.Repeat("-", MaxDepth+1)+"1", MaxDepth), "nested deeper than 1000 levels")
	ok := "a: " + strings.Repeat("!", MaxDepth) + "true"
	require.NoError(t, Check(ok, MaxDepth))
	_, err := parser.ParseFile("ok.cue", ok)
	require.NoError(t, err)
}

// Operations applied in sequence (operators, selectors, indexes, calls) build an expression as
// deep as the chain is long, which later passes recurse through, so a chain far longer than any
// real template is refused too.
func TestLongChainsOfOperationsAreRefused(t *testing.T) {
	long := 10*MaxDepth + 1
	for name, src := range map[string]string{
		"operators": "a: 1" + strings.Repeat("+1", long),
		"selectors": "a: b" + strings.Repeat(".c", long),
		"indexes":   "a: b" + strings.Repeat("[0]", long),
		"calls":     "a: f" + strings.Repeat("()", long),
	} {
		require.ErrorContains(t, Check(src, MaxDepth), "nested deeper than 1000 levels", name)
	}
	enum := make([]string, MaxDepth+1)
	for i := range enum {
		enum[i] = fmt.Sprintf("%q", fmt.Sprint("v", i))
	}
	require.NoError(t, Check("a: "+strings.Join(enum, " | "), MaxDepth), "an enum of a thousand values is not deep")
	require.NoError(t, Check("a: context.output.status.conditions[0].reason", MaxDepth))
}

// The parser resumes a string interpolation as soon as the interpolated expression ends, whatever
// token follows it. When the expression is malformed, a quote the parser reads as the end of the
// string can be the start of a string to a meter that waits for the closing parenthesis, and the
// nesting after it would be skipped as string content. Such source is measured conservatively.
func TestAMalformedInterpolationCannotHideNesting(t *testing.T) {
	deep := strings.Repeat("[", 200_000)
	for name, src := range map[string]string{
		"two operands":             `x: "\(a b"` + deep,
		"a stray token":            `x: "\(a ]"` + deep,
		"an early end in a group":  `x: "\((a b) + "` + deep + `")"`,
		"an early end in a call":   `x: "\(f(a, b c) + "` + deep + `")"`,
		"an early end in an index": `x: "\(a[b c] + "` + deep + `")"`,
		"no expression":            `x: "\()" "` + deep + `"`,
		"a missing operand":        `x: "\(a+)" '` + deep + `'`,
		"a newline":                `x: "\(a b` + "\n" + `) ` + deep,
		"a multi-line string":      `x: """` + "\n" + `\(a b` + "\n" + `) "` + deep,
		"an unterminated string":   `x: "\(a b "` + deep,
		"a nested interpolation":   `x: "\("\(a b"` + deep + `")"`,
		"a raw string":             `x: #"\#(a b)"# "` + deep + `"#`,
		"an unsupported body":      `x: "\({a: 1}.a ")"` + deep,
	} {
		require.ErrorContains(t, Check(src, MaxDepth), "nested deeper than 1000 levels", name)
	}
}

// Interpolations that real templates use are read exactly, so they cost no more than the nesting
// the parser gives them.
func TestWellFormedInterpolationsAreMeasuredExactly(t *testing.T) {
	for src, want := range map[string]int{
		`a: "\(b)"`:                                   1,
		`a: "\(b.c[0].d)-\(e)"`:                       2,
		`a: "\(strings.Join(b.c, ", "))"`:             2,
		`a: "\(f(b, "x", [1, 2,],)) \(-g + h quo 2)"`: 3,
		`a: "\(b + "\(c + "\(d)")")"`:                 3,
		`a: #"\#(b + "x")"#`:                          1,
		`a: "\(b)": "\(c)": 1`:                        2,
		`a: "\(!b && c != d || e =~ "x")"`:            2,
		`a: "\(b) " + "\(c)"`:                         1,
		`a: "\(b[1] * (c / 2))"`:                      2,
	} {
		require.Equal(t, want, Depth(src), "%q", src)
	}
	// A well-formed interpolation leaves the nesting after it measured as before.
	require.NoError(t, Check(`a: "\(strings.Join(b, ", "))", c: `+strings.Repeat("[", MaxDepth-1)+strings.Repeat("]", MaxDepth-1), MaxDepth))
}

// A closing bracket of the wrong kind does not end the level the parser is in, so it does not end
// the level the meter counts either.
func TestAMismatchedClosingBracketDoesNotEndALevel(t *testing.T) {
	require.Equal(t, 3, Depth(`a: [(}{]`))
	require.ErrorContains(t, Check("a: "+strings.Repeat("[)", MaxDepth+1), MaxDepth), "nested deeper than 1000 levels")
}

// Every kind of label chains: keywords, strings, interpolations, parenthesised and pattern labels
// nest a struct per label as identifiers do.
func TestEveryLabelKindChains(t *testing.T) {
	n := MaxDepth + 2
	for name, label := range map[string]string{
		"identifier":    "a: ",
		"keyword":       "if: ",
		"string":        `"a": `,
		"interpolation": `"\(a)": `,
		"parenthesised": "(a): ",
		"pattern":       "[string]: ",
		"literal":       "true: ",
	} {
		require.ErrorContains(t, Check(strings.Repeat(label, n)+"1", MaxDepth), "nested deeper than 1000 levels", name)
	}
}

// An operation chain builds an expression as deep as it is long, and an operand nested at the
// bottom of one chain adds its own chain beneath it, so the budget bounds the total.
func TestNestedOperationChainsAddUp(t *testing.T) {
	chain := strings.Repeat("+1", MaxDepth*chainFactor/10)
	src := "a: " + strings.Repeat("(", 20) + "1" + strings.Repeat(")"+chain, 20)
	require.ErrorContains(t, Check(src, MaxDepth), "nested deeper than 1000 levels")
	require.NoError(t, Check("a: (1"+chain+")"+chain, MaxDepth))
}

// A ! after an operand marks a required field only when a colon follows it: otherwise the parser
// reads it as a prefix operator and recurses through it.
func TestANotAfterAnOperandIsAPrefixUnlessAColonFollows(t *testing.T) {
	require.Equal(t, 0, Depth(`a!: 1`))
	require.Equal(t, 1, Depth(`a: [b!: 1]`))
	require.Equal(t, 4, Depth(`a: [1 !!!x]`))
	require.ErrorContains(t, Check("a: [1 "+strings.Repeat("!", MaxDepth+1)+"x]", MaxDepth), "nested deeper than 1000 levels")
}

// bulk is ordinary CUE, shallow but full of the bytes a distrusted source counts as levels: a
// template after one interpolation the meter cannot read would be refused for it.
var bulk = strings.Repeat("x: [1, {y: (2 + -3) * 4}]\n", 100)

// Struct literals, list comprehensions, open lists and quoted selectors in an interpolation are
// read as the parser reads them, so the source after them is measured, not distrusted.
func TestInterpolatedStructsComprehensionsAndQuotedSelectorsAreRead(t *testing.T) {
	for src, want := range map[string]int{
		`a: "\({b: 1}.b)"`:                                        2,
		`a: "\({b: 1, "c": 2, d?: 3, e!: 4,}.b)"`:                 2,
		`a: "\({}) \({b: {c: [1]}}.b)"`:                           4,
		`a: "\({"\(k)": v}[k])"`:                                  3,
		`a: "\({b, "\(c)", {d: 1}})"`:                             3,
		`a: "\({_leftPadHour & {hour: x}}.result):00"`:            3,
		`a: "\([for p in x {"\(p)"}])"`:                           4,
		`a: "\([for k, v in x if v > 0 let w = v {w}])"`:          3,
		`a: "\([for p in x for q in p {q}, 1, for r in y {r},])"`: 3,
		`a: "\([...int]) \([1, ...]) \([..., ]) \([...{b: 1}])"`:  3,
		`a: "\(b."c-d"."e".f)"`:                                   1,
	} {
		require.Equal(t, want, Depth(src), "%q", src)
		require.NoError(t, Check(src+"\n"+bulk, MaxDepth), "%q", src)
		_, err := parser.ParseFile("ok.cue", src)
		require.NoError(t, err, "%q", src)
	}
	// The interpolation used by the oam-library's postgres and redshift definitions.
	redshift := `t: "\({_leftPadHour & {hour: parameter.backupHour}}.result):00-\({_leftPadHour & {hour: parameter.backupHour + 1}}.result):00"`
	m := newMeter(redshift, MaxDepth, MaxDepth*chainFactor)
	m.run()
	require.Negative(t, m.distrustedAt)
}

// Reading these constructs keeps the meter sound: nesting inside them still counts, and a
// malformed one is still distrusted.
func TestInterpolatedStructsAndComprehensionsCannotHideNesting(t *testing.T) {
	deep := strings.Repeat("[", 200_000)
	require.ErrorContains(t, Check(`a: "\({b: `+strings.Repeat("[", MaxDepth)+strings.Repeat("]", MaxDepth)+`}.b)"`, MaxDepth), "nested deeper than 1000 levels")
	require.ErrorContains(t, Check(`a: "\([for p in x {b: `+strings.Repeat("(", MaxDepth)+"1"+strings.Repeat(")", MaxDepth)+`}])"`, MaxDepth), "nested deeper than 1000 levels")
	for name, src := range map[string]string{
		"a field without a comma":        `x: "\({a: 1 "` + deep,
		"an embedding followed by junk":  `x: "\({a b})" "` + deep + `"`,
		"a chained label":                `x: "\({a: b: 1})" "` + deep + `"`,
		"an early end in a field":        `x: "\({a: (b c]}) "` + deep + `"`,
		"a non-label before a colon":     `x: "\({a + b: 1}) "` + deep + `"`,
		"a double marker":                `x: "\({a?!: 1}) "` + deep + `"`,
		"a comprehension without a body": `x: "\([for p in x]) "` + deep + `"`,
		"a comma between clauses":        `x: "\([for p in x, if p {p}]) "` + deep + `"`,
		"an element after an open list":  `x: "\([..., 1]) "` + deep + `"`,
		"a comprehension after ...":      `x: "\([... for p in x {p}]) "` + deep + `"`,
		"a multi-line string selector":   `x: "\(a."""` + "\n" + `b""") "` + deep + `"`,
		"a newline after a body":         `x: """` + "\n" + `\([for p in x {p}` + "\n" + `]) "` + deep + `"`,
		"a struct in operator position":  `x: "\(a {b: 1}) "` + deep + `"`,
	} {
		require.ErrorContains(t, Check(src, MaxDepth), "nested deeper than 1000 levels", name)
	}
}

// A path's bound covers what Check measures for it, and stays within the limit for any ordinary
// key however many segments share its prefix.
func TestAPathBoundCoversWhatCheckMeasures(t *testing.T) {
	b := PathBound{}
	for _, segment := range []string{"labels", "app.kubernetes.io/name", "a-b", "quota"} {
		b = b.Join(segment)
	}
	require.True(t, b.Within(MaxDepth))
	require.True(t, PathBound{}.Join("env").Join(strings.Repeat("[", MaxDepth)).Within(MaxDepth))
	deep := PathBound{}.Join("env").Join(strings.Repeat("[", MaxDepth+1))
	require.False(t, deep.Within(MaxDepth))
	require.Error(t, Check("env."+strings.Repeat("[", MaxDepth+1), MaxDepth))
	long := PathBound{}
	for i := 0; i <= MaxDepth*chainFactor; i++ {
		long = long.Join("a")
	}
	require.True(t, long.Within(MaxDepth), "a chain of exactly the budget")
	require.NoError(t, Check("a"+strings.Repeat(".a", MaxDepth*chainFactor), MaxDepth))
	require.False(t, long.Join("a").Within(MaxDepth))
}

// Past a distrusted interpolation, text the meter reads as string content may be read by the
// parser as code: its label colons count as nesting and its operators as a chain.
func TestStringContentAfterADistrustedInterpolationCannotHideChains(t *testing.T) {
	wrap := func(body string) string { return `x: "\(a b'''` + "\n" + body + "\n" + `''')"` }
	for name, body := range map[string]string{
		"label chain":    strings.Repeat("a: ", 300) + "1",
		"selector chain": strings.Repeat("a.", 300) + "a",
		"unify chain":    strings.Repeat("a & ", 300) + "a",
		"div chain":      strings.Repeat("a div ", 300) + "a",
	} {
		require.ErrorContains(t, Check(wrap(body), 8), "could be nested deeper than 8 levels", name)
	}
	require.ErrorContains(t, Check(wrap(strings.Repeat("a: ", 2000)+"1"), MaxDepth), "could be nested deeper", "label chain at the limit")
	require.ErrorContains(t, Check(wrap(strings.Repeat("a & ", 20000)+"a"), MaxDepth), "could be nested deeper", "unify chain at the limit")
	// Content after a well-formed interpolation is not distrusted, so ordinary text costs nothing.
	require.NoError(t, Check(`x: "\(a) '''`+strings.Repeat("a: b. c & ", 2000)+`'''"`, MaxDepth))
}
