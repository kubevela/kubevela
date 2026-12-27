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

package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

// Condition limits a field to some values, or to the presence, of another
// field.
type Condition struct {
	// Ref names the other field as VelaUX resolves it from the field's own
	// form: `type` for a sibling, `../mode` for a field of the enclosing
	// object, `storage.kind` for a field of a child object.
	Ref string
	// Values the other field must take, for a value condition.
	Values []any
	// Exists is set for a presence condition: true when the other field must
	// be set, false when it must not.
	Exists *bool

	// path is the other field's path under parameter, to fill when
	// evaluating a condition that depends on this one.
	path cue.Path
}

// discriminator is a field whose value may decide which fields exist.
type discriminator struct {
	ref  string
	path cue.Path
	// values are an enum's or a bool's values; nil for a presence
	// discriminator.
	values []any
	// conds are the discriminator's own conditions: it exists only when
	// they hold, so they are filled whenever it is evaluated.
	conds []Condition
}

// key identifies a discriminator by the field it reads and the conditions
// it is evaluated under.
func (d *discriminator) key() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %t", d.path, d.values != nil)
	for _, c := range d.conds {
		fmt.Fprintf(&b, " %s=%v", c.path, c.Values)
		if c.Exists != nil {
			fmt.Fprintf(&b, "/%t", *c.Exists)
		}
	}
	return b.String()
}

// scope is an object being walked, as its descendants see it.
type scope struct {
	path  cue.Path
	discs []*discriminator
	// markers are the object's scope markers (see InstrumentClauses).
	markers []string
}

// outcome is one evaluation of a discriminator.
type outcome struct {
	value  any
	exists *bool
}

// object reads a struct's fields, and the fields an `if` adds depending on a
// field of the struct, of an enclosing struct or of a child struct.
func (w *walker) object(f *Field, v cue.Value, path cue.Path, refs []string, depth int) {
	f.Kind = KindObject
	own := w.scopeFor(v, path)
	var markErr error
	if w.gated {
		own.markers, markErr = scopeMarkersOf(v)
	}
	reachable := w.reachable(path, own.markers, markErr)
	w.scopes = append(w.scopes, own)
	base := w.fields(v, path, refs, depth)
	w.scopes = w.scopes[:len(w.scopes)-1]

	if pv := v.LookupPath(cue.MakePath(cue.AnyString)); pv.Exists() {
		// `...` reads as a `_` pattern: an open struct, not a map, unless it
		// declares nothing else.
		values := func() *Field {
			return w.field("", pv, appendPath(path, cue.AnyString), refs, depth+1)
		}
		switch {
		case len(base) == 0:
			f.Kind = KindMap
			f.Values = values()
		case pv.IncompleteKind() == cue.TopKind:
			f.Open = true
		default:
			f.Values = values()
		}
	}

	singles := append([]*discriminator(nil), own.discs...)
	for i := len(w.scopes) - 1; i >= 0 && reachable; i-- {
		up := strings.Repeat("../", len(w.scopes)-i)
		for _, d := range w.scopes[i].discs {
			singles = append(singles, &discriminator{ref: up + d.ref, path: d.path, values: d.values, conds: d.conds})
		}
	}
	singles = append(singles, w.childDiscriminators(base, path, "", childDepth)...)
	var queue [][]*discriminator
	for _, d := range singles {
		queue = append(queue, []*discriminator{d})
	}

	fields := base
	seen := map[string]bool{}
	joined := false
	for i := 0; ; i++ {
		if i == len(queue) && !joined {
			// Discriminators an `if` reads together are evaluated together,
			// once every one of them is known.
			joined = true
			queue = append(queue, w.conjunctions(queue)...)
		}
		if i == len(queue) {
			break
		}
		ds := queue[i]
		key := keyOf(ds)
		if seen[key] {
			continue
		}
		seen[key] = true
		var found []*discriminator
		var conditional bool
		fields, found, conditional = w.branch(ds, fields, path, refs, depth)
		for _, fd := range found {
			// Nesting deeper than the walk itself goes is a cycle, not a template.
			if len(fd.conds) <= maxDepth {
				queue = append(queue, []*discriminator{fd})
			}
		}
		d := ds[0]
		if conditional && len(ds) == 1 && d.values != nil && !strings.ContainsAny(d.ref, "./") && len(d.conds) == 0 {
			f.Discriminators = append(f.Discriminators, d.ref)
		}
	}
	f.Fields = w.sortBySource(fields)
}

// conjunctions are the sets of discriminators in the queue that an `if`
// reads together, by `&&` or by nesting, one per field read. An `if` with
// any other operator joining its terms reads none together.
func (w *walker) conjunctions(queue [][]*discriminator) [][]*discriminator {
	var out [][]*discriminator
	seen := map[string]bool{}
	for _, key := range sortedClauseKeys(w.clauses) {
		names := w.clauses[key].reads
		if len(names) < 2 {
			continue
		}
		var ds []*discriminator
		at := map[string]int{}
		for _, q := range queue {
			if len(q) != 1 || !containsString(names, lastLabel(q[0].path)) {
				continue
			}
			d, p := q[0], q[0].path.String()
			switch i, ok := at[p]; {
			case !ok:
				at[p] = len(ds)
				ds = append(ds, d)
			case ds[i].values == nil && d.values != nil:
				// A value implies presence, so the value discriminator covers both.
				ds[i] = d
			}
		}
		if len(ds) < 2 || seen[keyOf(ds)] {
			continue
		}
		seen[keyOf(ds)] = true
		out = append(out, ds)
	}
	return out
}

func lastLabel(p cue.Path) string {
	sels := p.Selectors()
	if len(sels) == 0 {
		return ""
	}
	return labelName(sels[len(sels)-1])
}

func keyOf(ds []*discriminator) string {
	keys := make([]string, 0, len(ds))
	for _, d := range ds {
		keys = append(keys, d.key())
	}
	return strings.Join(keys, " & ")
}

// scopeFor lists the fields of v that an `if` could read: those named in a
// condition and either finite (an enum or a bool) or optional.
func (w *walker) scopeFor(v cue.Value, path cue.Path) scope {
	s := scope{path: path}
	it, err := v.Fields(cue.Optional(true))
	if err != nil {
		return s
	}
	for it.Next() {
		sel := it.Selector()
		name := labelName(sel)
		if !w.condNames[name] {
			continue
		}
		// A regular selector: filling through `tls?` would add another
		// optional constraint rather than a value.
		fp := pathJoin(path, name)
		if values := finiteValues(it.Value()); values != nil {
			s.discs = append(s.discs, &discriminator{ref: name, path: fp, values: values})
		}
		if sel.ConstraintType() == cue.OptionalConstraint {
			s.discs = append(s.discs, &discriminator{ref: name, path: fp})
		}
	}
	return s
}

// childDepth bounds how far into child objects a condition is looked for.
const childDepth = 3

// childDiscriminators are the fields of child objects an `if` in this object
// could read, up to depth levels down, named by their dotted path.
func (w *walker) childDiscriminators(fields []*Field, path cue.Path, prefix string, depth int) []*discriminator {
	if depth == 0 {
		return nil
	}
	var out []*discriminator
	for _, c := range fields {
		if c.Kind != KindObject || len(c.Conditions) > 0 || !w.condNames[c.Name] {
			continue
		}
		cp := pathJoin(path, c.Name)
		for _, g := range c.Fields {
			if !w.condNames[g.Name] || len(g.Conditions) > 0 {
				continue
			}
			gp := pathJoin(cp, g.Name)
			ref := prefix + c.Name + "." + g.Name
			if values := g.values(); values != nil {
				out = append(out, &discriminator{ref: ref, path: gp, values: values})
			}
			if g.Optional && !g.HasDefault {
				out = append(out, &discriminator{ref: ref, path: gp})
			}
		}
		out = append(out, w.childDiscriminators(c.Fields, cp, prefix+c.Name+".", depth-1)...)
	}
	return out
}

// combinations lists every combination of the discriminators' outcomes, one
// outcome of each in order.
func combinations(ds []*discriminator) [][]outcome {
	outcomes := [][]outcome{nil}
	for _, d := range ds {
		var next [][]outcome
		for _, prefix := range outcomes {
			for _, o := range d.outcomes() {
				next = append(next, append(append([]outcome(nil), prefix...), o))
			}
		}
		outcomes = next
	}
	return outcomes
}

// branch evaluates the object for each outcome of the discriminators, every
// combination of them when there are several. A field every outcome produces
// is left as it is, or added without a condition when only the `if` bodies
// declare it; one only some produce gets a condition on each discriminator it
// depends on. A field whose shape, choices, requiredness or constraints differ
// by outcome is split into one field for each. Finite fields that only appear
// in some outcomes are returned as further discriminators, carrying the
// conditions that bring them.
func (w *walker) branch(ds []*discriminator, fields []*Field, path cue.Path, refs []string, depth int) ([]*Field, []*discriminator, bool) {
	if !w.budget(ds) {
		return fields, nil, false
	}
	var own []Condition
	for _, d := range ds {
		own = addConditions(own, d.conds...)
	}

	variants, order, evaluated, ok := w.variantsOf(ds, path, refs, depth)
	if !ok {
		return fields, nil, false
	}

	shapes := map[string]int{}
	produced := map[string]int{}
	for _, key := range order {
		shapes[variants[key].name]++
		produced[variants[key].name] += len(variants[key].in)
	}
	// unconditional are the fields read before the split with no condition;
	// matched, those a variant updates.
	unconditional := map[*Field]bool{}
	for _, f := range fields {
		if len(f.Conditions) == 0 {
			unconditional[f] = true
		}
	}
	matched := map[*Field]bool{}
	split := map[string]bool{}
	conditional := false
	var found []*discriminator
	for _, key := range order {
		vr := variants[key]
		everywhere := len(vr.in) == evaluated && shapes[vr.name] == 1
		existing := findField(fields, vr.name, vr.shape, shapes[vr.name] == 1)
		if existing != nil {
			matched[existing] = true
		}
		if everywhere && existing != nil {
			continue
		}
		var conds []Condition
		for i, d := range ds {
			in := project(vr.in, i)
			if everywhere || len(ds) > 1 && len(in) == len(d.outcomes()) {
				// Every outcome of this one produces the field.
				continue
			}
			conds = append(conds, d.condition(in))
		}
		if existing == nil && len(conds) == 0 && len(ds) > 1 && !everywhere {
			fields = w.splitByCombination(vr, ds, own, fields, path, refs, depth, split)
			conditional = true
			continue
		}
		if existing == nil {
			fl := w.branchField(vr.sub, vr.sel, vr.value, path, refs, depth)
			fl.pos = vr.value.Pos()
			fl.Conditions = addConditions(append([]Condition(nil), own...), conds...)
			fields = insertAfter(fields, fl, vr.prev)
			split[fl.Name] = true
			if w.condNames[fl.Name] {
				fp := pathJoin(path, fl.Name)
				if values := fl.values(); values != nil {
					found = append(found, &discriminator{ref: fl.Name, path: fp, values: values, conds: fl.Conditions})
				}
				if fl.Optional && !fl.HasDefault {
					found = append(found, &discriminator{ref: fl.Name, path: fp, conds: fl.Conditions})
				}
			}
		} else {
			existing.Conditions = addConditions(existing.Conditions, conds...)
			w.placeInClause(existing, vr.sub)
		}
		conditional = conditional || !everywhere
	}
	return dropShadowed(fields, unconditional, matched, split, produced, evaluated), found, conditional
}

// variant is one field of one shape and scalar key that some outcome of the
// discriminators produces, with the combinations that produce it.
type variant struct {
	name  string
	shape string
	sel   cue.Selector
	value cue.Value
	prev  string
	in    [][]outcome
	// sub is the struct of the first outcome that produced it.
	sub cue.Value
}

// variantsOf evaluates the object for every combination of the discriminators
// and groups the fields it finds by name, shape and scalar key, in the order
// they first appear. It reports the number of combinations that produced a
// field, and false when the walk has to stop.
func (w *walker) variantsOf(ds []*discriminator, path cue.Path, refs []string, depth int) (map[string]*variant, []string, int, bool) {
	var order []string
	variants := map[string]*variant{}
	evaluated := 0
	for _, combo := range combinations(ds) {
		if w.ctx != nil && w.ctx.Err() != nil {
			// One discriminator may have many values; stop between them.
			w.err = w.ctx.Err()
			return nil, nil, 0, false
		}
		sub := lookupShape(w.evaluate(ds, combo), path)
		if !sub.Exists() {
			continue
		}
		it, err := sub.Fields(cue.Optional(true))
		if err != nil {
			continue
		}
		evaluated++
		prev := ""
		for it.Next() {
			sel := it.Selector()
			name := labelName(sel)
			if reads(ds, pathJoin(path, name)) {
				prev = name
				continue
			}
			key := name + "|" + shapeOf(it.Value()) + w.scalarKey(sub, sel, it.Value(), path, refs, depth)
			vr, ok := variants[key]
			if !ok {
				vr = &variant{name: name, shape: key, sel: sel, value: it.Value(), prev: prev, sub: sub}
				variants[key] = vr
				order = append(order, key)
			}
			vr.in = append(vr.in, combo)
			prev = name
		}
	}
	return variants, order, evaluated, true
}

// splitByCombination adds one copy of the field for each combination it
// appears in, when those combinations are not a cross product of the
// discriminators, such as one guarded by `k == "a" && m == "x"` and by
// `k == "b" && m == "y"`: no condition per discriminator says that, so each
// copy carries the combination it applies to.
func (w *walker) splitByCombination(vr *variant, ds []*discriminator, own []Condition, fields []*Field, path cue.Path, refs []string, depth int, split map[string]bool) []*Field {
	for _, combo := range vr.in {
		var cc []Condition
		for i, d := range ds {
			cc = append(cc, d.condition([]outcome{combo[i]}))
		}
		fl := w.branchField(vr.sub, vr.sel, vr.value, path, refs, depth)
		fl.pos = vr.value.Pos()
		fl.Conditions = addConditions(append([]Condition(nil), own...), cc...)
		fields = insertAfter(fields, fl, vr.prev)
		split[fl.Name] = true
	}
	return fields
}

// dropShadowed removes a field read before the split that no outcome gives a
// copy of its own, once every outcome gives one under its name: the read with
// every body's constraints at once then stands for no outcome.
func dropShadowed(fields []*Field, unconditional, matched map[*Field]bool, split map[string]bool, produced map[string]int, evaluated int) []*Field {
	kept := fields[:0]
	for _, f := range fields {
		if unconditional[f] && !matched[f] && split[f.Name] && produced[f.Name] == evaluated {
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

// ErrSchemaBudget marks a template whose conditional fields take more
// evaluations to read than the generator spends on one; a caller falls back to
// the CUE encoder's schema, which does not read conditions.
var ErrSchemaBudget = errors.New("parameter schema generation exceeded its budget")

// maxDiscriminatorCombinations bounds the outcomes of two or more
// discriminators one `if` reads together, each evaluated by re-filling the
// whole template: eight bools, or an enum of 16 values beside another of 16.
// Real templates join two or three; the evaluations double with every bool
// added, and twelve already take seconds.
const maxDiscriminatorCombinations = 256

// maxSchemaFills bounds the re-evaluations of the template one walk makes,
// across every discriminator, each weighed by the template's size (see
// fillCostBytes): a template of a hundred conditional enums of a few values
// each uses well under a tenth of it, and the limit keeps a walk to about a
// second however the template's conditions are arranged.
const maxSchemaFills = 16384

// fillCostBytes is the template size one fill is charged for: a fill
// re-evaluates the whole template, so a fill of a template of n times this
// size costs n+1. Counted one each, the fills of an enum of 3000 values read
// alone took 26s; charged by size, the walk stops at under a thousand. The
// shipped templates weigh under 16 a fill and use a few fills each.
const fillCostBytes = 512

// budget reports whether the walk may evaluate every combination of ds,
// charging them, and records why not in w.err otherwise. Once it has failed,
// or ctx is done, nothing more is evaluated.
func (w *walker) budget(ds []*discriminator) bool {
	if w.err != nil {
		return false
	}
	if w.cancelled() {
		return false
	}
	combos, fills := 1, 0
	for _, d := range ds {
		combos *= d.outcomeCount()
		fills += len(d.conds) + 1
		// The cap is on joining: a single discriminator costs one
		// evaluation per value, which only the fills budget bounds, so a
		// large enum keeps its branches.
		if len(ds) > 1 && combos > maxDiscriminatorCombinations {
			w.err = fmt.Errorf("%w: an if reads %d fields together, more than the %d combinations of their values "+
				"the generator evaluates", ErrSchemaBudget, len(ds), maxDiscriminatorCombinations)
			return false
		}
	}
	w.fills += combos * fills * max(w.fillCost, 1)
	if w.fills > maxSchemaFills {
		w.err = fmt.Errorf("%w: reading the template's conditional fields takes more than %d evaluations",
			ErrSchemaBudget, maxSchemaFills)
		return false
	}
	return true
}

// outcomeCount is len(d.outcomes()), without building them.
func (d *discriminator) outcomeCount() int {
	if d.values == nil {
		return 2
	}
	return len(d.values)
}

// outcomes are the evaluations of a discriminator: each of its values, or
// the field set and unset.
func (d *discriminator) outcomes() []outcome {
	if d.values == nil {
		yes, no := true, false
		return []outcome{{exists: &yes}, {exists: &no}}
	}
	out := make([]outcome, 0, len(d.values))
	for _, v := range d.values {
		out = append(out, outcome{value: v})
	}
	return out
}

// reads reports whether one of the discriminators reads the field at p.
func reads(ds []*discriminator, p cue.Path) bool {
	for _, d := range ds {
		if p.String() == d.path.String() {
			return true
		}
	}
	return false
}

// project lists the distinct outcomes of the i-th discriminator among the
// combinations given.
func project(in [][]outcome, i int) []outcome {
	var out []outcome
	for _, combo := range in {
		o := combo[i]
		dup := false
		for _, x := range out {
			if x.equal(o) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, o)
		}
	}
	return out
}

func (o outcome) equal(x outcome) bool {
	if (o.exists == nil) != (x.exists == nil) {
		return false
	}
	if o.exists != nil {
		return *o.exists == *x.exists
	}
	return reflect.DeepEqual(o.value, x.value)
}

// addConditions adds the conditions conds does not already hold.
func addConditions(conds []Condition, add ...Condition) []Condition {
	for _, c := range add {
		if !containsCondition(conds, c) {
			conds = append(conds, c)
		}
	}
	return conds
}

func containsCondition(conds []Condition, c Condition) bool {
	for _, x := range conds {
		if x.Ref == c.Ref && reflect.DeepEqual(x.Values, c.Values) && reflect.DeepEqual(x.Exists, c.Exists) {
			return true
		}
	}
	return false
}

// evaluate fills the discriminators' own conditions and one outcome of each.
func (w *walker) evaluate(ds []*discriminator, combo []outcome) cue.Value {
	root := w.root
	for _, d := range ds {
		for _, c := range d.conds {
			root = fill(root, c.path, c.Values, c.Exists)
		}
	}
	for i, d := range ds {
		var values []any
		if combo[i].exists == nil {
			values = []any{combo[i].value}
		}
		root = fill(root, d.path, values, combo[i].exists)
	}
	return root
}

func fill(root cue.Value, path cue.Path, values []any, exists *bool) cue.Value {
	switch {
	case len(values) > 0:
		return root.FillPath(path, values[0])
	case exists != nil && *exists:
		// Filling an optional field with top makes it present without
		// narrowing it; an optional field cannot be looked up until then.
		return root.FillPath(path, root.Context().CompileString("_"))
	}
	return root
}

// condition is the condition a field meets when it appears for the given
// outcomes of the discriminator.
func (d *discriminator) condition(in []outcome) Condition {
	c := Condition{Ref: d.ref, path: d.path}
	if d.values == nil {
		c.Exists = in[0].exists
		return c
	}
	for _, o := range in {
		c.Values = append(c.Values, o.value)
	}
	return c
}

// values are the values a finite field can take: an enum's, or a bool's.
func (f *Field) values() []any {
	switch {
	case f.Kind == KindBool:
		return []any{true, false}
	case len(f.Enum) > 1:
		return f.Enum
	}
	return nil
}

// finiteValues reads the values of an enum or bool field without walking
// anything deeper.
func finiteValues(v cue.Value) []any {
	k := v.IncompleteKind() &^ cue.NullKind
	if k == cue.BoolKind {
		return []any{true, false}
	}
	if op, args := unwrap(v); op == cue.OrOp {
		var out []any
		for _, a := range args {
			if !a.IsConcrete() || a.IncompleteKind()&(cue.StructKind|cue.ListKind) != 0 {
				return nil
			}
			var x any
			if a.Decode(&x) != nil {
				return nil
			}
			if x != nil && !containsValue(out, x) {
				out = append(out, x)
			}
		}
		if len(out) > 1 {
			return out
		}
	}
	return nil
}

// shapeOf distinguishes fields of one name that take different shapes, or
// offer different choices, in different outcomes.
func shapeOf(v cue.Value) string {
	k, _ := effectiveKind(v)
	return (k &^ cue.NullKind).String() + choiceKey(finiteValues(v))
}

// choiceKey keys a finite field's values; it is empty for any other field.
func choiceKey(values []any) string {
	if values == nil {
		return ""
	}
	return jsonKey(values)
}

// jsonKey encodes a key's parts as JSON, so values that print alike ("a b"
// and "a", "b"; 1 and "1") key apart.
func jsonKey(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(b)
}

// scalarKey keys a scalar field of one outcome by what its form shows: whether
// it is required, its default, choices, constraints, help and hints. It is
// empty for any other field. parent is the outcome's struct, whose active `if`
// body gives the field's help and hints.
func (w *walker) scalarKey(parent cue.Value, sel cue.Selector, v cue.Value, path cue.Path, refs []string, depth int) string {
	if k, _ := effectiveKind(v); k&(cue.StructKind|cue.ListKind) != 0 {
		return ""
	}
	return w.branchField(parent, sel, v, path, refs, depth).scalarKey()
}

// branchField reads the field one outcome's struct parent gives sel, with the
// help, hints and requiredness of the `if` body that declares it.
func (w *walker) branchField(parent cue.Value, sel cue.Selector, v cue.Value, path cue.Path, refs []string, depth int) *Field {
	f := w.field(labelName(sel), v, appendPath(path, sel), refs, depth+1)
	w.placeInClause(f, parent)
	f.Optional = sel.ConstraintType() == cue.OptionalConstraint || f.HasDefault
	return f
}

// scalarKey is the key walker.scalarKey gives the value a scalar field was
// read from.
func (f *Field) scalarKey() string {
	switch f.Kind {
	case KindObject, KindMap, KindArray, KindOneOf:
		return ""
	default:
		// Scalars, keyed below.
	}
	return "|" + jsonKey([]any{
		f.Optional, f.Nullable, f.HasDefault, f.Default, f.Enum,
		f.Min, f.Max, f.ExclusiveMin, f.ExclusiveMax, f.MinLength, f.MaxLength, f.MultipleOf,
		f.Patterns, f.NotPatterns, f.NotEqual,
		f.Description, f.Immutable, f.UI,
	})
}

// findField finds the field a variant updates: the one of its name and shape,
// or, when the name takes only one shape, the one of its name.
func findField(fields []*Field, name, key string, oneShape bool) *Field {
	var byName *Field
	count := 0
	for _, f := range fields {
		if f.Name != name {
			continue
		}
		count++
		byName = f
		if name+"|"+f.shape()+choiceKey(f.values())+f.scalarKey() == key {
			return f
		}
	}
	if oneShape && count == 1 && len(byName.Conditions) == 0 {
		// The unconditional read took this field's shape from the
		// discriminator's default; any shape of it is the same field.
		return byName
	}
	return nil
}

// shape is the key shapeOf gives the value a field was read from.
func (f *Field) shape() string {
	switch f.Kind {
	case KindString, KindBytes:
		return cue.StringKind.String()
	case KindInt:
		return cue.IntKind.String()
	case KindNumber:
		return cue.NumberKind.String()
	case KindBool:
		return cue.BoolKind.String()
	case KindArray:
		return cue.ListKind.String()
	case KindObject, KindMap:
		return cue.StructKind.String()
	default:
		// Other kinds need nothing here.
	}
	return string(f.Kind)
}

// insertAfter places fl after the field named prev, or first when prev is
// empty or absent; sortBySource settles the final order.
func insertAfter(fields []*Field, fl *Field, prev string) []*Field {
	at := 0
	for i, x := range fields {
		if x.Name == prev {
			at = i + 1
		}
	}
	out := append([]*Field(nil), fields[:at]...)
	out = append(out, fl)
	return append(out, fields[at:]...)
}

// sortBySource orders fields as the template declares them. The value lists a
// field an `if` adds before the struct's own, and gives it the `if`'s
// position, so fields of one clause are ordered by the clause's labels.
func (w *walker) sortBySource(fields []*Field) []*Field {
	for _, f := range fields {
		if !f.pos.IsValid() && f.clause == "" {
			return fields
		}
	}
	rank := func(f *Field) (int, int) {
		if c, ok := w.clauses[f.clause]; ok {
			return c.offset, c.index(f.Name)
		}
		off := f.pos.Position().Offset
		if c, ok := w.clauses[offsetKey(off)]; ok {
			return off, c.index(f.Name)
		}
		return off, 0
	}
	sort.SliceStable(fields, func(i, j int) bool {
		ao, ai := rank(fields[i])
		bo, bi := rank(fields[j])
		if ao != bo {
			return ao < bo
		}
		return ai < bi
	})
	return fields
}

// clauseField is a field an `if` body declares.
type clauseField struct {
	name string
	doc  string
}

// clause is an `if` body: where it sits and the fields it declares.
type clause struct {
	offset int
	fields []clauseField
	// reads are the names the `if` clauses guarding the body read, its own
	// and those of the bodies enclosing it, when every one of those clauses
	// is a conjunction.
	reads []string
	// outside are the names declared around the body, by the struct holding
	// the comprehension and by every `if` body enclosing it, with their
	// comments there. The nearest declaration wins.
	outside map[string]string
}

func (c clause) index(name string) int {
	for i, f := range c.fields {
		if f.name == name {
			return i
		}
	}
	return 0
}

// clauseMarker prefixes the definition InstrumentClauses puts in each `if`
// body. A definition is never listed as a field, so it changes no schema, but
// its presence in an evaluated struct says the body is active.
const clauseMarker = "#velaClause"

// offsetKey keys a clause that carries no marker by its position.
func offsetKey(off int) string {
	return fmt.Sprintf("@%d", off)
}

// scopeMarker prefixes the definition InstrumentClauses puts, unconditionally,
// in each struct holding a comprehension. Its presence in an evaluated struct
// says a comprehension of the template writes into it, so the discriminators
// of the enclosing objects can change its fields.
const scopeMarker = "#velaScope"

// InstrumentClauses marks every body of a comprehension made only of `if`
// clauses. A name several bodies declare has one position and one doc comment
// for all of them, so only the markers say which body a field came from.
// Bodies with a `for` clause are left alone: they can embed a scalar, which a
// definition field would conflict with. Every struct holding a comprehension
// gets a scope marker too (see scopeMarker).
func InstrumentClauses(src string) string {
	f, err := parser.ParseFile("template", src, parser.ParseComments)
	if err != nil {
		return src
	}
	n, scopes := 0, 0
	scopeOf := func() ast.Decl {
		m := &ast.Field{Label: ast.NewIdent(fmt.Sprintf("%s%d", scopeMarker, scopes)), Value: ast.NewIdent("_")}
		scopes++
		return m
	}
	ast.Walk(f, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.File:
			if hasComprehension(node.Decls) {
				// After the package clause and imports, which must come first.
				at := 0
				for i, d := range node.Decls {
					switch d.(type) {
					case *ast.Package, *ast.ImportDecl:
						at = i + 1
					}
				}
				node.Decls = append(append(append([]ast.Decl(nil), node.Decls[:at]...), scopeOf()), node.Decls[at:]...)
			}
			return true
		case *ast.StructLit:
			if hasComprehension(node.Elts) {
				node.Elts = append([]ast.Decl{scopeOf()}, node.Elts...)
			}
			return true
		}
		c, ok := node.(*ast.Comprehension)
		if !ok {
			return true
		}
		body, ok := c.Value.(*ast.StructLit)
		if !ok {
			return true
		}
		for _, cl := range c.Clauses {
			if _, ok := cl.(*ast.IfClause); !ok {
				return true
			}
		}
		marker := &ast.Field{Label: ast.NewIdent(fmt.Sprintf("%s%d", clauseMarker, n)), Value: ast.NewIdent("_")}
		body.Elts = append([]ast.Decl{marker}, body.Elts...)
		n++
		return true
	}, nil)
	out, err := format.Node(f)
	if err != nil {
		return src
	}
	return string(out)
}

func hasComprehension(decls []ast.Decl) bool {
	for _, d := range decls {
		if _, ok := d.(*ast.Comprehension); ok {
			return true
		}
	}
	return false
}

// reach is where the comprehensions of one struct write besides the struct
// itself: the labels of its fields they declare, or anywhere beneath it when
// one declares what has no plain label (a pattern, a dynamic label, an
// embedding).
type reach struct {
	labels map[string]bool
	wild   bool
}

// scanScopes reads the scope markers InstrumentClauses put in src, with the
// reach of each struct's comprehensions. gated is set only when every
// comprehension sits in a marked struct, so that an object without a marker
// is known to hold none; otherwise every object is treated as holding one.
func scanScopes(src string) (map[string]reach, bool) {
	scopes := map[string]reach{}
	f, err := parser.ParseFile("template", src, parser.ParseComments)
	if err != nil {
		return scopes, false
	}
	total, marked := 0, 0
	mark := func(decls []ast.Decl) {
		key := ""
		for _, d := range decls {
			if name, ok := declName(d); ok && strings.HasPrefix(name, scopeMarker) {
				key = name
			}
		}
		if key == "" {
			return
		}
		r := reach{labels: map[string]bool{}}
		for _, d := range decls {
			if c, ok := d.(*ast.Comprehension); ok {
				marked++
				r.add(c)
			}
		}
		scopes[key] = r
	}
	ast.Walk(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.File:
			mark(n.Decls)
		case *ast.StructLit:
			mark(n.Elts)
		case *ast.Comprehension:
			total++
		}
		return true
	}, nil)
	return scopes, total == marked
}

// add records where a comprehension's body writes, the bodies of the
// comprehensions it holds included.
func (r *reach) add(c *ast.Comprehension) {
	body, ok := c.Value.(*ast.StructLit)
	if !ok {
		r.wild = true
		return
	}
	for _, el := range body.Elts {
		switch el := el.(type) {
		case *ast.Field:
			name, ok := declName(el)
			if !ok {
				r.wild = true
				continue
			}
			if !strings.HasPrefix(name, clauseMarker) && !strings.HasPrefix(name, scopeMarker) {
				r.labels[name] = true
			}
		case *ast.Comprehension:
			r.add(el)
		case *ast.LetClause, *ast.Ellipsis, *ast.Attribute, *ast.CommentGroup:
			// Nothing written beneath the struct.
		default:
			r.wild = true
		}
	}
}

// scopeMarkersOf lists the scope markers of an evaluated struct.
func scopeMarkersOf(v cue.Value) ([]string, error) {
	it, err := v.Fields(cue.Definitions(true))
	if err != nil {
		return nil, err
	}
	var out []string
	for it.Next() {
		if name := it.Selector().String(); strings.HasPrefix(name, scopeMarker) {
			out = append(out, name)
		}
	}
	return out, nil
}

// reachable reports whether the discriminators of the enclosing objects can
// change the fields of the object at path, whose own scope markers are
// markers: a comprehension writes into it, its own or one of an enclosing
// object that declares the label leading to it. Re-evaluating the others
// cannot find anything and costs a fill of the whole template per outcome.
func (w *walker) reachable(path cue.Path, markers []string, markErr error) bool {
	if !w.gated || markErr != nil || len(markers) > 0 {
		return true
	}
	sels := path.Selectors()
	for _, s := range w.scopes {
		up := len(s.path.Selectors())
		if len(s.markers) == 0 || up >= len(sels) {
			continue
		}
		next := sels[up]
		for _, m := range s.markers {
			r := w.scopeReach[m]
			if r.wild || next.LabelType() != cue.StringLabel && len(r.labels) > 0 || r.labels[labelName(next)] {
				return true
			}
		}
	}
	return false
}

// clauseOf finds the active `if` body of the struct v that declares name.
func (w *walker) clauseOf(v cue.Value, name string) (string, clauseField, bool) {
	keys := make([]string, 0, len(w.clauses))
	for key := range w.clauses {
		if strings.HasPrefix(key, clauseMarker) {
			keys = append(keys, key)
		}
	}
	// Source order, so a name two active bodies declare resolves to the first.
	sort.Slice(keys, func(i, j int) bool { return w.clauses[keys[i]].offset < w.clauses[keys[j]].offset })
	for _, key := range keys {
		c := w.clauses[key]
		for _, cf := range c.fields {
			if cf.name == name && v.LookupPath(cue.ParsePath(key)).Exists() {
				return key, cf, true
			}
		}
	}
	return "", clauseField{}, false
}

// placeInClause records which `if` body a field came from, and takes its
// description and hints from that body's comment, since Doc() gives every
// body's. A body with no comment takes the comment of the name's declaration
// outside the bodies, or none.
func (w *walker) placeInClause(f *Field, parent cue.Value) {
	key, cf, ok := w.clauseOf(parent, f.Name)
	if !ok {
		return
	}
	f.clause = key
	text := cf.doc
	if text == "" {
		text = w.clauses[key].outside[f.Name]
	}
	f.apply(parseDoc(text))
}

// fieldComment is the comment written above a field.
func fieldComment(fd *ast.Field) string {
	var doc []string
	for _, cg := range ast.Comments(fd) {
		if cg.Doc {
			doc = append(doc, cg.Text())
		}
	}
	return strings.Join(doc, "\n")
}

// scanSource collects every identifier an `if` clause reads, which bounds the
// fields worth evaluating as discriminators, and the labels each `if` body
// declares, which orders the fields it adds.
func scanSource(src string) (map[string]bool, map[string]clause) {
	names := map[string]bool{}
	clauses := map[string]clause{}
	f, err := parser.ParseFile("template", src, parser.ParseComments)
	if err != nil {
		return names, clauses
	}
	// guards are the names the `if` clauses of a comprehension and of those
	// enclosing it read; mixed is set when one of the clauses is not a
	// conjunction.
	type guards struct {
		reads []string
		mixed bool
	}
	var stack []guards
	// declared are the names each comprehension's enclosing struct declares.
	// An `if` body also carries the names its own comprehension sees, so a
	// declaration reaches bodies nested at any depth.
	declared := map[*ast.Comprehension]map[string]string{}
	inherited := map[*ast.StructLit]map[string]string{}
	note := func(elts []ast.Decl, base map[string]string) {
		names := map[string]string{}
		for name, doc := range base {
			names[name] = doc
		}
		for _, el := range elts {
			if fd, ok := el.(*ast.Field); ok {
				if name, _, err := ast.LabelName(fieldLabel(fd.Label)); err == nil {
					names[name] = fieldComment(fd)
				}
			}
		}
		for _, el := range elts {
			if c, ok := el.(*ast.Comprehension); ok {
				declared[c] = names
			}
		}
	}
	ast.Walk(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.File:
			note(n.Decls, nil)
		case *ast.StructLit:
			note(n.Elts, inherited[n])
		}
		c, ok := n.(*ast.Comprehension)
		if !ok {
			return true
		}
		if body, ok := c.Value.(*ast.StructLit); ok {
			inherited[body] = declared[c]
		}
		var g guards
		if len(stack) > 0 {
			outer := stack[len(stack)-1]
			g = guards{reads: append([]string(nil), outer.reads...), mixed: outer.mixed}
		}
		for _, cl := range c.Clauses {
			ic, ok := cl.(*ast.IfClause)
			if !ok {
				continue
			}
			g.mixed = g.mixed || !conjunctive(ic.Condition)
			ast.Walk(ic.Condition, func(n ast.Node) bool {
				var name string
				switch n := n.(type) {
				case *ast.Ident:
					name = n.Name
				case *ast.SelectorExpr:
					if label, _, err := ast.LabelName(n.Sel); err == nil {
						name = label
					}
				case *ast.IndexExpr:
					if lit, ok := n.Index.(*ast.BasicLit); ok {
						name = literalString(lit)
					}
				}
				if name != "" {
					names[name] = true
					if !containsString(g.reads, name) {
						g.reads = append(g.reads, name)
					}
				}
				return true
			}, nil)
		}
		stack = append(stack, g)
		if body, ok := c.Value.(*ast.StructLit); ok && len(c.Clauses) > 0 {
			cl := clause{offset: c.Clauses[0].Pos().Offset(), outside: declared[c]}
			if !g.mixed {
				cl.reads = g.reads
			}
			key := offsetKey(cl.offset)
			for _, el := range body.Elts {
				fd, ok := el.(*ast.Field)
				if !ok {
					continue
				}
				name, _, err := ast.LabelName(fieldLabel(fd.Label))
				if err != nil {
					continue
				}
				if strings.HasPrefix(name, clauseMarker) {
					key = name
					continue
				}
				if strings.HasPrefix(name, scopeMarker) {
					continue
				}
				cl.fields = append(cl.fields, clauseField{name: name, doc: fieldComment(fd)})
			}
			clauses[key] = cl
		}
		return true
	}, func(n ast.Node) {
		if _, ok := n.(*ast.Comprehension); ok {
			stack = stack[:len(stack)-1]
		}
	})
	return names, clauses
}

// conjunctive reports whether a condition is a conjunction of terms that
// each read without `&&` or `||`, so it holds exactly when every term does.
func conjunctive(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return conjunctive(e.X)
	case *ast.BinaryExpr:
		if e.Op == token.LAND {
			return conjunctive(e.X) && conjunctive(e.Y)
		}
	}
	logic := false
	ast.Walk(e, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && (b.Op == token.LAND || b.Op == token.LOR) {
			logic = true
		}
		return !logic
	}, nil)
	return !logic
}

// sortedClauseKeys lists the clauses in source order.
func sortedClauseKeys(clauses map[string]clause) []string {
	keys := make([]string, 0, len(clauses))
	for key := range clauses {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return clauses[keys[i]].offset < clauses[keys[j]].offset })
	return keys
}

// lookupShape looks path up in v, reading a list's element or a map's value
// from beneath a default: looked into directly, `*[...] | [...T]` resolves to
// the default's entries rather than T.
func lookupShape(v cue.Value, path cue.Path) cue.Value {
	for _, sel := range path.Selectors() {
		switch {
		case sel == cue.AnyIndex:
			elem, ok := listElem(v)
			if !ok {
				return cue.Value{}
			}
			v = elem
		case sel == cue.AnyString:
			v = v.LookupPath(cue.MakePath(cue.AnyString))
		default:
			v = v.LookupPath(cue.MakePath(sel))
		}
	}
	return v
}
