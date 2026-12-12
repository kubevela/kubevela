/*
Copyright 2025 The KubeVela Authors.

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

package defkit_test

import (
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"

	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

// paramErr fills the definition's parameter with value and reports whether the
// generated schema accepts it, as the controller evaluates it.
func paramErr(t *testing.T, def defkit.Definition, value map[string]any) error {
	t.Helper()
	src := def.ToCue()
	v := cuecontext.New().CompileString(src + "\ncontext: _\n")
	if err := v.Err(); err != nil {
		t.Fatalf("generated CUE does not compile: %v\n%s", err, src)
	}
	v = v.FillPath(cue.ParsePath("template.parameter"), value)
	return v.LookupPath(cue.ParsePath("template.parameter")).Validate()
}

func expectSchema(t *testing.T, def defkit.Definition, good, bad map[string]any) {
	t.Helper()
	if err := paramErr(t, def, good); err != nil {
		t.Errorf("valid value %v rejected: %v\n%s", good, err, def.ToCue())
	}
	if err := paramErr(t, def, bad); err == nil {
		t.Errorf("invalid value %v accepted\n%s", bad, def.ToCue())
	}
}

func withHelper(name string, helper defkit.Param, params ...defkit.Param) *defkit.ComponentDefinition {
	return defkit.NewComponent("c").Helper(name, helper).Params(params...).
		Template(func(tpl *defkit.Template) {})
}

func notBad() *defkit.Validator {
	return defkit.Validate("name must not be bad").FailWhen(defkit.LocalField("name").Eq("bad"))
}

func TestHelperScalarConstraints(t *testing.T) {
	cases := map[string]struct {
		helper    defkit.Param
		good, bad any
	}{
		"pattern":  {defkit.String("n").Pattern("^[a-z]+$"), "abc", "ABC"},
		"minLen":   {defkit.String("n").MinLen(3), "abc", "ab"},
		"notEmpty": {defkit.String("n").NotEmpty(), "a", ""},
		"values":   {defkit.String("n").Values("a", "b"), "a", "c"},
		"enum":     {defkit.Enum("n").Values("a", "b"), "b", "c"},
		"float":    {defkit.Float("n").Min(1.5), 2.0, 1.0},
		"bool":     {defkit.Bool("n"), true, "yes"},
		"int":      {defkit.Int("n").Min(1).Max(3), 2, 4},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := withHelper("H", tc.helper, defkit.Object("v").WithSchemaRef("H"))
			expectSchema(t, c, map[string]any{"v": tc.good}, map[string]any{"v": tc.bad})
		})
	}
}

func TestHelperArrayConstraints(t *testing.T) {
	items := defkit.Array("a").WithFields(defkit.String("name")).MaxItems(1)
	c := withHelper("H", items, defkit.Object("v").WithSchemaRef("H"))
	expectSchema(t, c,
		map[string]any{"v": []any{map[string]any{"name": "x"}}},
		map[string]any{"v": []any{map[string]any{"name": "x"}, map[string]any{"name": "y"}}})

	strs := defkit.StringList("a")
	c = withHelper("H", strs, defkit.Object("v").WithSchemaRef("H"))
	expectSchema(t, c, map[string]any{"v": []any{"x"}}, map[string]any{"v": []any{1}})

	validated := defkit.Array("a").WithFields(defkit.String("name")).Validators(notBad())
	c = withHelper("H", validated, defkit.Object("v").WithSchemaRef("H"))
	expectSchema(t, c,
		map[string]any{"v": []any{map[string]any{"name": "ok"}}},
		map[string]any{"v": []any{map[string]any{"name": "bad"}}})
}

func TestHelperObjectValidators(t *testing.T) {
	obj := defkit.Object("o").WithFields(defkit.String("name")).Validators(notBad())
	c := withHelper("H", obj, defkit.Object("v").WithSchemaRef("H"))
	expectSchema(t, c,
		map[string]any{"v": map[string]any{"name": "ok"}},
		map[string]any{"v": map[string]any{"name": "bad"}})
}

func TestHelperDefinitionsInOtherKinds(t *testing.T) {
	h := defkit.String("n").MinLen(3)
	defs := map[string]defkit.Definition{
		"trait":  defkit.NewTrait("t").Helper("H", h).Params(defkit.Object("v").WithSchemaRef("H")).Template(func(tpl *defkit.Template) {}),
		"policy": defkit.NewPolicy("p").Helper("H", h).Params(defkit.Object("v").WithSchemaRef("H")),
		"step":   defkit.NewWorkflowStep("s").Helper("H", h).Params(defkit.Object("v").WithSchemaRef("H")),
	}
	for name, def := range defs {
		t.Run(name, func(t *testing.T) {
			expectSchema(t, def, map[string]any{"v": "abc"}, map[string]any{"v": "ab"})
		})
	}
}

func TestMapValidatorsInEverySchemaForm(t *testing.T) {
	fields := defkit.Object("o").WithFields(defkit.String("name"))
	t.Run("WithSchemaRef", func(t *testing.T) {
		c := withHelper("H", fields, defkit.Object("v").WithSchemaRef("H").Validators(notBad()))
		expectSchema(t, c,
			map[string]any{"v": map[string]any{"name": "ok"}},
			map[string]any{"v": map[string]any{"name": "bad"}})
	})
	t.Run("WithSchema", func(t *testing.T) {
		c := defkit.NewComponent("c").Params(defkit.Object("v").WithSchema("{name: string}").Validators(notBad())).
			Template(func(tpl *defkit.Template) {})
		expectSchema(t, c,
			map[string]any{"v": map[string]any{"name": "ok"}},
			map[string]any{"v": map[string]any{"name": "bad"}})
	})
	t.Run("OfSchemaRef", func(t *testing.T) {
		c := withHelper("H", fields, defkit.Map("v").OfSchemaRef("H").Validators(notBad()))
		expectSchema(t, c,
			map[string]any{"v": map[string]any{"k": map[string]any{"name": "ok"}}},
			map[string]any{"v": map[string]any{"k": map[string]any{"name": "bad"}}})
	})
	t.Run("OfObject", func(t *testing.T) {
		c := defkit.NewComponent("c").Params(defkit.Map("v").OfObject(defkit.String("name")).Validators(notBad())).
			Template(func(tpl *defkit.Template) {})
		expectSchema(t, c,
			map[string]any{"v": map[string]any{"k": map[string]any{"name": "ok"}}},
			map[string]any{"v": map[string]any{"k": map[string]any{"name": "bad"}}})
	})
}

func TestArrayValidatorsInEverySchemaForm(t *testing.T) {
	fields := defkit.Object("o").WithFields(defkit.String("name"))
	t.Run("WithSchemaRef", func(t *testing.T) {
		c := withHelper("H", fields, defkit.Array("v").WithSchemaRef("H").Validators(notBad()))
		expectSchema(t, c,
			map[string]any{"v": []any{map[string]any{"name": "ok"}}},
			map[string]any{"v": []any{map[string]any{"name": "bad"}}})
	})
	t.Run("scalar elements cannot carry validators", func(t *testing.T) {
		c := defkit.NewComponent("c").Params(defkit.StringList("v").Validators(notBad())).
			Template(func(tpl *defkit.Template) {})
		expectPanic(t, "Validators", func() { _ = c.ToCue() })
	})
	t.Run("raw schema cannot carry validators", func(t *testing.T) {
		c := defkit.NewComponent("c").Params(defkit.Array("v").WithSchema("[...{name: string}]").Validators(notBad())).
			Template(func(tpl *defkit.Template) {})
		expectPanic(t, "Validators", func() { _ = c.ToCue() })
	})
}

// A helper is a CUE definition (#H), and definitions are closed, so a closed
// object helper rejects unknown fields without a close() wrapper.
func TestHelperClosedObjectStaysClosed(t *testing.T) {
	closed := defkit.Object("o").WithFields(defkit.String("name")).Closed()
	c := withHelper("H", closed, defkit.Object("v").WithSchemaRef("H"))
	expectSchema(t, c,
		map[string]any{"v": map[string]any{"name": "ok"}},
		map[string]any{"v": map[string]any{"name": "ok", "extra": "x"}})
}

func TestHelperDynamicMap(t *testing.T) {
	c := withHelper("H", defkit.DynamicMap().ValueType(defkit.ParamTypeString), defkit.Object("v").WithSchemaRef("H"))
	expectSchema(t, c,
		map[string]any{"v": map[string]any{"k": "x"}},
		map[string]any{"v": map[string]any{"k": 1}})
}

func upperMessage() *defkit.Validator {
	return defkit.ValidateValue(defkit.StringsToUpper(defkit.Lit("name must not be bad"))).
		FailWhen(defkit.LocalField("name").Eq("bad")).WithName("_notBad")
}

// A validator message that calls a CUE package brings its import when the
// validator sits on a trait helper or inside a conditional branch.
func TestValidatorMessageImportsOnHelpersAndBranches(t *testing.T) {
	helper := defkit.Object("o").WithFields(defkit.String("name")).Validators(upperMessage())
	trait := defkit.NewTrait("t").Helper("H", helper).Params(defkit.Object("v").WithSchemaRef("H")).
		Template(func(tpl *defkit.Template) {})
	expectSchema(t, trait,
		map[string]any{"v": map[string]any{"name": "ok"}},
		map[string]any{"v": map[string]any{"name": "bad"}})

	branch := defkit.Object("v").WithFields(defkit.String("name"), defkit.Bool("strict")).ConditionalFields(
		defkit.WhenParam(defkit.LocalField("strict").Eq(true)).Validators(upperMessage()))
	comp := defkit.NewComponent("c").Params(branch).Template(func(tpl *defkit.Template) {})
	expectSchema(t, comp,
		map[string]any{"v": map[string]any{"name": "bad", "strict": false}},
		map[string]any{"v": map[string]any{"name": "bad", "strict": true}})
}

func TestArrayValidatorsWithRawSchemaAndFields(t *testing.T) {
	c := defkit.NewComponent("c").Params(defkit.Array("v").WithSchema("[...{name: string}]").
		WithFields(defkit.String("name")).Validators(notBad())).
		Template(func(tpl *defkit.Template) {})
	expectPanic(t, "Validators", func() { _ = c.ToCue() })
}

// A OneOf helper renders as a struct holding the discriminator and its
// branches. Written like a parameter, the branches landed at template top
// level, where the discriminator they test does not exist, and the definition
// no longer compiled.
func TestHelperOneOf(t *testing.T) {
	oneOf := func() *defkit.OneOfParam {
		return defkit.OneOf("mode").Variants(
			defkit.Variant("a").WithFields(defkit.Field("x", defkit.ParamTypeString)),
			defkit.Variant("b").WithFields(defkit.Field("y", defkit.ParamTypeInt)),
		)
	}
	defs := map[string]func(h defkit.Param) defkit.Definition{
		"component": func(h defkit.Param) defkit.Definition {
			return withHelper("Mode", h, defkit.Object("v").WithSchemaRef("Mode"))
		},
		"trait": func(h defkit.Param) defkit.Definition {
			return defkit.NewTrait("t").Helper("Mode", h).Params(defkit.Object("v").WithSchemaRef("Mode")).
				Template(func(tpl *defkit.Template) {})
		},
	}
	helpers := map[string]func() defkit.Param{
		"required":    func() defkit.Param { return oneOf() },
		"withDefault": func() defkit.Param { return oneOf().Default("a") },
	}
	for kind, def := range defs {
		for hname, h := range helpers {
			t.Run(kind+"/"+hname, func(t *testing.T) {
				d := def(h())
				expectSchema(t, d,
					map[string]any{"v": map[string]any{"mode": "a", "x": "s"}},
					map[string]any{"v": map[string]any{"mode": "c"}})
				expectSchema(t, d,
					map[string]any{"v": map[string]any{"mode": "b", "y": 1}},
					map[string]any{"v": map[string]any{"mode": "b", "y": "s"}})
			})
		}
	}
}
