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
	"bufio"
	"os"
	"regexp"
	"strings"
	"testing"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"
)

// fuzzLimit is the depth limit the fuzz test checks sources against: small, so that a source
// that hides its nesting from the meter is caught at sizes the fuzzer produces.
const fuzzLimit = 8

// parserLevels and astLevels bound how many productions the parser recurses through, and how
// many AST nodes it nests, for one level of nesting the meter counts: a bracket inside a field
// costs the most, at about seven and four.
const parserLevels, astLevels, slack = 10, 6, 24

// FuzzAcceptedSourceStaysWithinTheLimit checks, for any source, well-formed or not, that Check
// accepts, that CUE's parser recurses no deeper, and builds no deeper an AST, than the limit
// allows.
func FuzzAcceptedSourceStaysWithinTheLimit(f *testing.F) {
	deep := strings.Repeat("[", 4*parserLevels*fuzzLimit)
	for _, seed := range []string{
		`a: {b: [1, (2)]}`,
		`a: b: c: 1`,
		`a: "x\(b + "\(c)")"`,
		`a: "\(strings.Join(b, ", "))"`,
		`a: [for x in y if x.z {x}]`,
		`a: !!!true`,
		`a: 1 + 2 * -3 & >=0 | *"x"`,
		`a: b.c[0](d)`,
		`if a.b {c: 1}`,
		`x: "\(a b"` + deep,
		`x: "\((a b) + "` + deep + `")"`,
		`x: "\(a+)" '` + deep + `'`,
		`x: "\(a b` + "\n" + `) ` + deep,
		`x: [1 !!!!!!!!!!!!!!!!!!!!!!!!!x]`,
		`x: ` + strings.Repeat("[)", 40),
		`x: ` + strings.Repeat("[-],", 40),
		`"\(a)": "\(b)": (c): [d]: if: 1`,
		`x: (` + strings.Repeat("(", 10) + "1" + strings.Repeat(")+1+1+1", 10) + `)`,
		`x: "\({a: 1, "b": [2], c?: {d: 3}, e!: 4, f}.a)"`,
		`x: "\({_l & {h: y}}.r):00"`,
		`x: "\({"\(k)": v, (k): w, [string]: u}[k])"`,
		`x: "\([for k, v in y if v let w = v for z in w {z}, 1, ...int])"`,
		`x: "\([..., ]) \([...]) \(a."b-c".d)"`,
		`x: "\({a: 1 "` + deep,
		`x: "\([for p in y]) "` + deep + `"`,
		`x: "\({a: (b c]}) "` + deep + `"`,
		`x: "\([... for p in y {p}]) "` + deep + `"`,
		`x: "\(a b'''` + "\n" + strings.Repeat("a: ", 40) + "1\n'''" + `)"`,
		`x: "\(a b'''` + "\n" + strings.Repeat("a.", 400) + "a\n'''" + `)"`,
		`x: "\(a b'''` + "\n" + strings.Repeat("a & ", 400) + "a\n'''" + `)"`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 4096 {
			return
		}
		m := newMeter(src, -1, -1)
		m.run()
		depth, longest := m.deepest, m.longest+m.chainBound
		if depth > len(src) || longest > len(src) || m.bound > len(src) {
			// Check accepts any source no longer than the limit without reading it.
			t.Fatalf("%q measures depth %d, chain %d, bound %d: more than its %d bytes", src, depth, longest, m.bound, len(src))
		}
		whole, joined := PathBound{}.Join(src), PathBound{}
		for _, segment := range strings.Split(src, ".") {
			joined = joined.Join(segment)
		}
		if whole != joined || depth > whole.depth || longest > whole.chain {
			t.Fatalf("%q measures depth %d, chain %d, beyond its path bound %+v (joined %+v)", src, depth, longest, whole, joined)
		}
		if Check(src, fuzzLimit) != nil {
			return
		}
		if got := parserDepth(src); got > parserLevels*fuzzLimit+slack {
			t.Fatalf("Check accepts %q (depth %d), which the parser recurses %d deep", src, depth, got)
		}
		file, _ := parser.ParseFile("fuzz.cue", src)
		if got := astDepth(file); got > astLevels*(fuzzLimit+longest)+slack {
			t.Fatalf("Check accepts %q (depth %d, chain %d), whose AST nests %d deep", src, depth, longest, got)
		}
	})
}

// tracePosition matches the "line:col: " prefix of a parser trace line. The column is padded
// to three characters, so a column below 100 is preceded by spaces.
var tracePosition = regexp.MustCompile(`^\s*\d+:\s*\d+: `)

// parserDepth is how deep CUE's parser recurses through src, as its trace indents it.
func parserDepth(src string) int {
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	deepest := make(chan int)
	go func() {
		defer r.Close()
		d := 0
		lines := bufio.NewScanner(r)
		lines.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for lines.Scan() {
			// Each line is "%5d:%3d: " (line and column) and two characters a level.
			line := tracePosition.ReplaceAllString(lines.Text(), "")
			n := 0
			for strings.HasPrefix(line, ". ") {
				n, line = n+1, line[2:]
			}
			if n > d {
				d = n
			}
		}
		deepest <- d
	}()
	func() {
		stdout := os.Stdout
		os.Stdout = w
		defer func() {
			os.Stdout = stdout
			_ = w.Close()
		}()
		_, _ = parser.ParseFile("fuzz.cue", src, parser.Trace)
	}()
	return <-deepest
}

func astDepth(n ast.Node) int {
	if n == nil {
		return 0
	}
	deepest, depth := 0, 0
	ast.Walk(n, func(ast.Node) bool {
		depth++
		if depth > deepest {
			deepest = depth
		}
		return true
	}, func(ast.Node) { depth-- })
	return deepest
}
