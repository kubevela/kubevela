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

// Package nesting measures how deeply CUE source nests before it is parsed. CUE's parser
// recurses once per level with no limit, and a deep enough source overflows the stack, which
// is fatal to the process: no recover catches it.
package nesting

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"cuelang.org/go/cue/scanner"
	"cuelang.org/go/cue/token"
)

// MaxDepth is the deepest nesting CUE source handed to the parser may have. Shipped definitions
// nest at most 20 levels; at about 3 KB of stack a level, this costs a few megabytes.
const MaxDepth = 1000

// chainFactor scales the depth limit to the longest chain of operations one expression may apply
// in sequence: a chain builds an expression as deep as it is long, which the compiler recurses
// through, but real templates chain far less than they nest, so it is given more room.
const chainFactor = 10

// Check refuses src when it nests deeper than max, or chains more than chainFactor times max
// operations in one expression.
func Check(src string, max int) error {
	if len(src) <= max {
		// Every level, operation and distrusted byte the meter counts takes a byte of its own.
		return nil
	}
	m := newMeter(src, max, max*chainFactor)
	m.run()
	switch {
	case m.distrustedAt >= 0 && m.bound > max:
		return fmt.Errorf("CUE could be nested deeper than %d levels: the string interpolation at byte %d "+
			"is not an expression whose end can be found without parsing it, so everything after it is counted as nesting", max, m.distrustedAt)
	case m.distrustedAt >= 0 && m.longest+m.chainBound > max*chainFactor:
		return fmt.Errorf("CUE could be nested deeper than %d levels: the string interpolation at byte %d "+
			"is not an expression whose end can be found without parsing it, so every operator after it in string content is counted as chained", max, m.distrustedAt)
	case m.deepest > max || m.longest > max*chainFactor:
		return fmt.Errorf("CUE is nested deeper than %d levels", max)
	}
	return nil
}

// Depth is the deepest nesting of src: braces, brackets, parentheses, string interpolations,
// chained labels (a: b: c: nests a struct per label after the first) and prefix operators, as the
// parser recurses through them. Strings and comments do not count.
func Depth(src string) int {
	levels, _ := measure(src, -1, -1)
	return levels
}

// recursive lists the bytes of every token through which CUE's parser may recurse: brackets,
// and prefix operators. Where the meter cannot tell code from string content, it counts each of
// these bytes as a level of nesting, which no reading of the source can exceed.
const recursive = "{[(!-+*<>="

// chained lists the bytes of every token that applies an operation to an operand.
const chained = "+-*<>=!&|/^~.[("

// what says what the expression read in an interpolation expects next.
type what uint8

const (
	// anOperand is expected at the start of an expression and after an operator.
	anOperand what = iota
	// anOperandOrClose is expected where a list or argument list may also end.
	anOperandOrClose
	// anOperator, a selector, an index, a call, a separator or the end is expected after an
	// operand.
	anOperator
	// aSelector is expected after a period.
	aSelector
	// aMarkedColon is expected after the ? or ! that marks a field.
	aMarkedColon
	// aForKey, aForCommaOrIn, aForValue and anIn are expected through the head of a for clause,
	// aLetName and aLetBind through the head of a let clause.
	aForKey
	aForCommaOrIn
	aForValue
	anIn
	aLetName
	aLetBind
	// aCommaOrClose is expected after a comprehension in a list; aClose after the comma that
	// follows an open list's ellipsis.
	aCommaOrClose
	aClose
)

// kind is what the parser reads in a level opened inside an interpolation.
type kind uint8

const (
	group kind = iota
	call
	index
	list
	interpolation
	structLit
)

// level is what one bracket level holds while it is read.
type level struct {
	// closer is the bracket that ends the level: the parser does not leave a level for a closing
	// bracket of another kind. The top level has none.
	closer token.Token
	// interpolation marks a level opened by a string interpolation, which the scanner leaves the
	// caller to resume at its closing parenthesis.
	interpolation bool
	// labels counts the labels the field being read has chained.
	labels int
	// prefix counts the prefix operators applied to the operand being read.
	prefix int
	// ops counts the operations (binary operators, selectors, indexes, calls) the expression being
	// read has applied in sequence, and nested the longest chain a level closed in that expression
	// built beneath it; longest is the longest chain any expression of the level built.
	ops, nested, longest int
	// read marks a level inside a string interpolation, whose expression is read token by token:
	// the parser resumes the string where the expression ends, wherever that is, so the meter
	// must know where it ends too. kind and want are what it reads there.
	read bool
	kind kind
	want what
	// labelOnly says the declaration being read in a struct literal is so far a single label,
	// which a colon makes a field; clause says a list is reading a comprehension's clauses, up to
	// its body; ellipsis says a list has read the ellipsis that opens it.
	labelOnly, clause, ellipsis bool
}

// meter is the state measure keeps while it reads src.
type meter struct {
	src                   string
	s                     scanner.Scanner
	file                  *token.File
	levels                []level
	stopLevels, stopChain int
	deepest, longest      int
	// chained, prefix and ops total, over the open levels, the depth labels and prefix operators
	// add and the operations applied.
	chained, prefix, ops int
	// operand says the last token ended an operand, which decides whether an operator is binary
	// or prefix and whether a bracket indexes or calls what came before it.
	interpolating, label, operand bool
	// marker says the last token was a ! after an operand: a required field's marker if a colon
	// follows, a prefix operator otherwise.
	marker bool
	// opening is the kind of the level the next opening bracket opens inside an interpolation.
	opening kind
	// distrustedAt is the offset of the first token in an interpolation that the meter cannot
	// read as the parser does, or -1; bound is the nesting it then counts for the source, and
	// chainBound the operations it counts in what it reads as string content after it.
	distrustedAt, bound, chainBound int
}

func newMeter(src string, stopLevels, stopChain int) *meter {
	m := &meter{src: src, levels: []level{{}}, stopLevels: stopLevels, stopChain: stopChain, distrustedAt: -1}
	m.file = token.NewFile("", -1, len(src))
	m.s.Init(m.file, []byte(src), func(token.Pos, string, []interface{}) {}, scanner.ScanComments)
	return m
}

// measure reads src with CUE's scanner, which is iterative, and returns its deepest nesting and
// its longest chain of operations, stopping once either passes its stop (when not negative).
func measure(src string, stopLevels, stopChain int) (deepest, longest int) {
	m := newMeter(src, stopLevels, stopChain)
	m.run()
	return m.deepest, m.longest
}

func (m *meter) run() {
	for {
		pos, tok, lit := m.s.Scan()
		if tok == token.EOF || m.next(m.file.Offset(pos), tok, lit) {
			return
		}
	}
}

func (m *meter) top() *level { return &m.levels[len(m.levels)-1] }

// stop records the depth so far and reports whether either stop is passed.
func (m *meter) stop() bool {
	if d := len(m.levels) - 1 + m.chained + m.prefix; d > m.deepest {
		m.deepest = d
	}
	if c := m.ops + m.top().nested; c > m.longest {
		m.longest = c
	}
	return m.stopLevels >= 0 && m.deepest > m.stopLevels || m.stopChain >= 0 && m.longest+m.chainBound > m.stopChain
}

func (m *meter) endOperand() {
	m.prefix -= m.top().prefix
	m.top().prefix = 0
}

// endChain ends the chain of operations the level's expression applies.
func (m *meter) endChain() {
	l := m.top()
	if c := l.ops + l.nested; c > l.longest {
		l.longest = c
	}
	m.ops -= l.ops
	l.ops, l.nested = 0, 0
}

func (m *meter) endExpr() {
	m.endOperand()
	if n := m.top().labels; n > 1 {
		m.chained -= n - 1
	}
	m.top().labels = 0
	m.endChain()
}

// apply counts an operation applied to the expression being read.
func (m *meter) apply() bool {
	m.top().ops++
	m.ops++
	return m.stop()
}

// addPrefix counts a prefix operator applied to the operand being read.
func (m *meter) addPrefix() bool {
	m.top().prefix++
	m.prefix++
	return m.stop()
}

// next reads one token at offset off, reporting whether a stop is passed.
//
//nolint:gocyclo // one case per token the parser treats differently
func (m *meter) next(off int, tok token.Token, lit string) bool {
	if m.distrustedAt >= 0 && (tok == token.STRING || tok == token.INTERPOLATION || tok == token.COMMENT || tok == token.ATTRIBUTE) {
		if m.distrustText(lit) {
			return true
		}
	}
	if m.marker && tok != token.COMMENT {
		m.marker = false
		if tok != token.COLON {
			// The ! was a prefix operator.
			m.operand, m.label = false, false
			if m.addPrefix() {
				return true
			}
		}
	}
	if tok != token.COMMENT && m.distrustedAt < 0 && m.top().read && !(tok == token.LPAREN && m.interpolating) && !m.follow(tok, lit) {
		if m.distrust(off) {
			return true
		}
	}
	wasOperand := m.operand
	m.operand = false
	switch {
	case tok == token.COMMENT || tok == token.ATTRIBUTE:
		m.operand = wasOperand
		return false
	case tok == token.INTERPOLATION:
		m.interpolating, m.label = true, false
		return false
	case tok.IsLiteral() || tok == token.TRUE || tok == token.FALSE || tok == token.NULL:
		return m.literal(tok, lit, wasOperand)
	case tok == token.NOT && wasOperand:
		// a!: marks a required field; any other ! after an operand is a prefix operator, which
		// the next token tells.
		m.marker = true
		m.interpolating, m.operand = false, wasOperand
		return false
	case tok == token.OPTION:
		// a?: marks an optional field
		m.interpolating, m.operand = false, wasOperand
		return false
	case tok == token.COLON:
		if m.colon() {
			return true
		}
	case tok == token.COMMA || tok == token.SEMICOLON:
		m.endExpr()
	case tok == token.LBRACE || tok == token.LBRACK || tok == token.LPAREN:
		if m.open(tok, wasOperand) {
			return true
		}
	case tok == token.RBRACE || tok == token.RBRACK || tok == token.RPAREN:
		return m.close(tok)
	case tok.IsOperator():
		if m.operator(tok, wasOperand) {
			return true
		}
	case tok.IsKeyword():
		// A keyword can be a label.
		m.interpolating, m.label = false, true
		return false
	}
	m.interpolating, m.label = false, false
	return false
}

// literal reads an identifier, string, number or keyword literal. quo, rem, div and mod after an
// operand are the binary operators of those names.
func (m *meter) literal(tok token.Token, lit string, wasOperand bool) bool {
	if tok == token.IDENT && wasOperand && (lit == "quo" || lit == "rem" || lit == "div" || lit == "mod") {
		m.endOperand()
		m.interpolating, m.label = false, false
		return m.apply()
	}
	m.interpolating, m.operand, m.label = false, true, true
	return false
}

// operator reads an operator token: binary after an operand, prefix otherwise where CUE allows it.
func (m *meter) operator(tok token.Token, wasOperand bool) bool {
	switch tok {
	case token.NOT:
		return m.addPrefix()
	case token.ADD, token.SUB, token.MUL, token.LSS, token.LEQ, token.GEQ, token.GTR,
		token.NEQ, token.MAT, token.NMAT, token.EQL:
		if !wasOperand {
			return m.addPrefix()
		}
		m.endOperand()
		return m.apply()
	case token.AND, token.OR, token.QUO, token.POW, token.LAND, token.LOR:
		m.endOperand()
		return m.apply()
	case token.BIND, token.ARROW:
		m.endOperand()
		m.endChain()
	case token.PERIOD:
		return wasOperand && m.apply()
	default:
	}
	return false
}

// colon ends the value read before it and, after a label, chains the field's labels.
func (m *meter) colon() bool {
	m.endOperand()
	m.endChain()
	if !m.label {
		return false
	}
	m.top().labels++
	if m.top().labels > 1 {
		m.chained++
		return m.stop()
	}
	return false
}

// open reads an opening bracket: an index or call after an operand, a struct after a
// comprehension clause's expression, a new level either way.
func (m *meter) open(tok token.Token, wasOperand bool) bool {
	if wasOperand && tok == token.LBRACE {
		m.endOperand()
		m.endChain()
	} else if wasOperand && m.apply() {
		return true
	}
	l := level{closer: closing[tok], interpolation: tok == token.LPAREN && m.interpolating}
	if m.distrustedAt < 0 && (l.interpolation || m.top().read) {
		l.read, l.kind, l.want = true, m.opening, anOperand
		if l.interpolation {
			l.kind = interpolation
		}
		if l.kind == list || l.kind == call || l.kind == structLit {
			l.want = anOperandOrClose
		}
	}
	m.levels = append(m.levels, l)
	return m.stop()
}

var closing = map[token.Token]token.Token{token.LPAREN: token.RPAREN, token.LBRACK: token.RBRACK, token.LBRACE: token.RBRACE}

// close reads a closing bracket. One of another kind than the level's does not end it, as the
// parser does not leave the level for it either; one that ends an interpolation resumes the
// string, which sets the state for the rest of the string itself.
func (m *meter) close(tok token.Token) bool {
	m.interpolating, m.label = false, false
	if len(m.levels) == 1 || tok != m.top().closer {
		return false
	}
	m.endExpr()
	closed := *m.top()
	m.levels = m.levels[:len(m.levels)-1]
	if closed.longest > m.top().nested {
		m.top().nested = closed.longest
	}
	if closed.interpolation {
		// The rest of the string, up to its end or its next interpolation.
		rest := m.s.ResumeInterpolation()
		if m.distrustedAt >= 0 && m.distrustText(rest) {
			return true
		}
		m.interpolating = strings.HasSuffix(rest, "(")
		m.operand = !m.interpolating
		m.label = m.operand
		return m.stop()
	}
	m.operand, m.label = true, true
	return m.stop()
}

// follow reads a token of an expression in an interpolation as the parser does, and reports
// whether the expression goes on with it. Only common expressions are read: operands,
// prefix and binary operators, selectors (quoted or not), indexes, calls, parentheses, lists
// (open or with comprehensions) and struct literals of plain fields and embeddings. Anything
// else, valid or not, may end the expression early in the parser and is distrusted.
//
// A struct literal, and a list, is read to its closing bracket as strictly as an expression: the
// parser leaves it there only when every declaration in it ends where the grammar says, and an
// error inside it can skip the closing bracket, so the meter must see every token as it does.
//
//nolint:gocyclo // a state machine over CUE's grammar positions
func (m *meter) follow(tok token.Token, lit string) bool {
	l := m.top()
	labelOnly := l.labelOnly
	l.labelOnly = false
	switch l.want {
	case aSelector:
		l.want = anOperator
		return tok == token.IDENT || tok == token.STRING && strings.HasPrefix(lit, `"`) && !strings.HasPrefix(lit, `""`)
	case aMarkedColon:
		l.want = anOperand
		return tok == token.COLON
	case aForKey:
		l.want = aForCommaOrIn
		return tok == token.IDENT
	case aForCommaOrIn:
		l.want = anOperand
		if tok == token.COMMA && lit == "," {
			l.want = aForValue
			return true
		}
		return tok == token.IN
	case aForValue:
		l.want = anIn
		return tok == token.IDENT
	case anIn:
		l.want = anOperand
		return tok == token.IN
	case aLetName:
		l.want = aLetBind
		return tok == token.IDENT
	case aLetBind:
		l.want = anOperand
		return tok == token.BIND
	case aCommaOrClose:
		l.want = anOperandOrClose
		return tok == token.COMMA && lit == "," || tok == l.closer
	case aClose:
		return tok == l.closer
	case anOperand, anOperandOrClose:
		// A declaration of a struct literal starts where an operand or the end is expected.
		declaration := l.kind == structLit && l.want == anOperandOrClose
		listElement := l.kind == list && l.want == anOperandOrClose && !l.ellipsis
		switch {
		case tok == token.IDENT, tok == token.INT, tok == token.FLOAT, tok == token.STRING, tok == token.INTERPOLATION,
			tok == token.BOTTOM, tok == token.TRUE, tok == token.FALSE, tok == token.NULL:
			l.want = anOperator
			l.labelOnly = declaration && (tok == token.IDENT || tok == token.STRING || tok == token.INTERPOLATION)
			return true
		case prefixOperator(tok):
			l.want = anOperand
			return true
		case tok == token.LPAREN, tok == token.LBRACK, tok == token.LBRACE:
			l.want, m.opening = anOperator, group
			switch tok {
			case token.LBRACK:
				m.opening = list
			case token.LBRACE:
				m.opening = structLit
			default: // a parenthesis: the group set above
			}
			return true
		case listElement && tok == token.ELLIPSIS:
			// What follows is the type of the remaining elements, or the end.
			l.ellipsis = true
			return true
		case l.ellipsis && l.want == anOperandOrClose && tok == token.COMMA && lit == ",":
			l.want = aClose
			return true
		case listElement && tok == token.FOR:
			l.want, l.clause = aForKey, true
			return true
		case listElement && tok == token.IF:
			l.want, l.clause = anOperand, true
			return true
		}
		return l.want == anOperandOrClose && tok == l.closer
	default: // anOperator
		switch {
		case l.clause && tok == token.FOR:
			l.want = aForKey
			return true
		case l.clause && tok == token.IF:
			l.want = anOperand
			return true
		case l.clause && tok == token.LET:
			l.want = aLetName
			return true
		case l.clause && tok == token.LBRACE:
			// The comprehension's body.
			l.want, l.clause, m.opening = aCommaOrClose, false, structLit
			return true
		case binaryOperator(tok, lit):
			l.want = anOperand
			return true
		case tok == token.PERIOD:
			l.want = aSelector
			return true
		case tok == token.LPAREN:
			m.opening = call
			return true
		case tok == token.LBRACK:
			m.opening = index
			return true
		case tok == token.COMMA && lit == ",":
			l.want = anOperandOrClose
			if l.ellipsis {
				l.want = aClose
			}
			return !l.clause && (l.kind == list || l.kind == call || l.kind == structLit)
		case labelOnly && tok == token.COLON:
			l.want = anOperand
			return true
		case labelOnly && (tok == token.OPTION || tok == token.NOT):
			l.want = aMarkedColon
			return true
		}
		// A comprehension's clauses end only at its body.
		return !l.clause && tok == l.closer
	}
}

func prefixOperator(tok token.Token) bool {
	switch tok {
	case token.ADD, token.SUB, token.NOT, token.MUL, token.LSS, token.LEQ, token.GEQ, token.GTR,
		token.NEQ, token.MAT, token.NMAT:
		return true
	default:
		return false
	}
}

func binaryOperator(tok token.Token, lit string) bool {
	switch tok {
	case token.ADD, token.SUB, token.MUL, token.QUO, token.AND, token.OR, token.LAND, token.LOR,
		token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ, token.MAT, token.NMAT:
		return true
	case token.IDENT:
		return lit == "quo" || lit == "rem" || lit == "div" || lit == "mod"
	default:
		return false
	}
}

// distrust gives up reading the source as the parser does from offset off on: the parser may
// resume the string anywhere around it, and read as code what the meter would skip as string
// content. Every byte after it that could open a level of nesting is counted as one.
func (m *meter) distrust(off int) bool {
	m.distrustedAt = off
	m.bound = len(m.levels) - 1 + m.chained + m.prefix
	for i := off; i < len(m.src); i++ {
		if strings.IndexByte(recursive, m.src[i]) >= 0 {
			m.bound++
		}
	}
	if m.bound > m.deepest {
		m.deepest = m.bound
	}
	return m.stop()
}

// distrustText counts, in text after a distrusted interpolation that the meter reads as string
// content but the parser may read as code, what distrust does not: every colon as a level, as it
// may chain a label, and every byte or word that may apply an operation as one in a chain.
// Recursive bytes are already counted by distrust.
func (m *meter) distrustText(text string) bool {
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == ':' {
			m.bound++
		}
		if strings.IndexByte(chained, c) >= 0 {
			m.chainBound++
		}
	}
	for _, word := range [...]string{"quo", "rem", "div", "mod"} {
		m.chainBound += strings.Count(text, word)
	}
	if m.bound > m.deepest {
		m.deepest = m.bound
	}
	return m.stop()
}

// CheckJSONStrings refuses a JSON document any of whose strings nests deeper than max as CUE,
// naming the first such field. It is for objects, such as definitions, that carry CUE in their
// string fields. A document that does not decode is left to the caller's decoder to report.
func CheckJSONStrings(raw []byte, max int) error {
	var doc interface{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil //nolint:nilerr // the caller's decoder reports it
	}
	return checkStrings(doc, "", max)
}

func checkStrings(v interface{}, path string, max int) error {
	switch val := v.(type) {
	case string:
		if err := Check(val, max); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	case map[string]interface{}:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			child := k
			if path != "" {
				child = path + "." + k
			}
			if err := checkStrings(val[k], child, max); err != nil {
				return err
			}
		}
	case []interface{}:
		for i, item := range val {
			if err := checkStrings(item, fmt.Sprintf("%s[%d]", path, i), max); err != nil {
				return err
			}
		}
	}
	return nil
}
