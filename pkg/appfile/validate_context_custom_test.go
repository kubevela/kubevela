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

package appfile

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/features"
)

func TestContextCustomPaths(t *testing.T) {
	cases := map[string]struct {
		templates []string
		want      [][]string
	}{
		"none": {
			templates: []string{`output: name: context.name`},
		},
		"a key": {
			templates: []string{`parameter: team: *context.custom.team | string`},
			want:      [][]string{{"team"}},
		},
		"a nested key keeps its full path": {
			templates: []string{`x: context.custom.org.team`},
			want:      [][]string{{"org", "team"}},
		},
		"a quoted key": {
			templates: []string{`x: context.custom["cost-centre"]`},
			want:      [][]string{{"cost-centre"}},
		},
		"a dynamic index stops the path": {
			templates: []string{`k: "a"
x: context.custom.org[k]`},
			want: [][]string{{"org"}},
		},
		"a selector after a dynamic index does not extend the path": {
			templates: []string{`k: "a"
x: context.custom.org[k].team`},
			want: [][]string{{"org"}},
		},
		"a selector after an integer index does not extend the path": {
			templates: []string{`x: context.custom.items[0].name`},
			want:      [][]string{{"items"}},
		},
		"a read inside a dynamic index is recorded": {
			templates: []string{`x: context.custom.items[context.custom.key]`},
			want:      [][]string{{"items"}, {"key"}},
		},
		"a read through an alias keeps its full path": {
			templates: []string{`_org: context.custom.org
x: _org.team`},
			want: [][]string{{"org"}, {"org", "team"}},
		},
		"a read through a let keeps its full path": {
			templates: []string{`let org = context.custom.org
x: org.team`},
			want: [][]string{{"org"}, {"org", "team"}},
		},
		"a read through an alias of an alias keeps its full path": {
			templates: []string{`_custom: context.custom
_org: _custom.org
x: _org.team`},
			want: [][]string{{"org"}, {"org", "team"}},
		},
		"a read through an alias of context keeps its full path": {
			templates: []string{`_ctx: context
x: _ctx.custom.org.team
y: _ctx.name`},
			want: [][]string{{"org", "team"}},
		},
		"a field that shadows an alias is not followed": {
			templates: []string{`_org: context.custom.org
x: {_org: team: "a", t: _org.team}`},
			want: [][]string{{"org"}},
		},
		"aliases that refer to each other are not followed": {
			templates: []string{`_a: _b
_b: _a
x: _a.team`},
		},
		"custom alone has no key": {
			templates: []string{`if context.custom != _|_ {x: 1}`},
		},
		"another context field is ignored": {
			templates: []string{`x: context.customer.team`},
		},
		"duplicates and several templates are merged and sorted": {
			templates: []string{
				`a: context.custom.zone
b: context.custom.team`,
				`c: context.custom.team`,
			},
			want: [][]string{{"team"}, {"zone"}},
		},
		"a template that does not parse contributes nothing": {
			templates: []string{`x: {`, `y: context.custom.team`},
			want:      [][]string{{"team"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, contextCustomPaths(tc.templates...))
		})
	}
}

func TestContextDefaultedParams(t *testing.T) {
	cases := map[string]struct {
		template string
		want     map[string]bool
	}{
		"none": {
			template: `parameter: {team: string, replicas: *1 | int}`,
		},
		"a default from context": {
			template: `parameter: team: *context.custom.team | string`,
			want:     map[string]bool{"team": true},
		},
		"nested, in either struct form": {
			template: `parameter: {
	meta: team: *context.custom.org.team | string
	spec: {zone: *context.custom.zone | string}
}`,
			want: map[string]bool{"meta.team": true, "spec.zone": true},
		},
		"a default computed from context": {
			template: `import "strings"
parameter: team: *strings.ToLower(context.custom.team) | string`,
			want: map[string]bool{"team": true},
		},
		"a parameter given as a definition": {
			template: `parameter: #P
#P: team: *context.custom.team | string`,
			want: map[string]bool{"team": true},
		},
		"a field given as a definition holding the default": {
			template: `parameter: team: #Team
#Team: *context.custom.team | string`,
			want: map[string]bool{"team": true},
		},
		"a nested field given as a definition holding the default": {
			template: `parameter: meta: owner: #Owner
#Owner: *context.custom.owner | string`,
			want: map[string]bool{"meta.owner": true},
		},
		"a definition unified into the parameter": {
			template: `parameter: #P & {replicas: *1 | int}
#P: team: *context.custom.team | string`,
			want: map[string]bool{"team": true},
		},
		"a definition embedded in the parameter": {
			template: `parameter: {
	#P
	replicas: *1 | int
}
#P: meta: team: *context.custom.team | string`,
			want: map[string]bool{"meta.team": true},
		},
		"a definition that refers to itself": {
			template: `parameter: #P
#P: {next?: #P, team: *context.custom.team | string}`,
			want: map[string]bool{"team": true},
		},
		"a default from context through an alias": {
			template: "_team: context.custom.team\nparameter: team: *_team | string",
			want:     map[string]bool{"team": true},
		},
		"a default from context through a let": {
			template: "let t = context.custom.team\nparameter: team: *t | string",
			want:     map[string]bool{"team": true},
		},
		"a default from a field of an alias": {
			template: "_org: context.custom.org\nparameter: team: *_org.team | string",
			want:     map[string]bool{"team": true},
		},
		"context outside the default does not count": {
			template: `parameter: team: *"x" | context.custom.team`,
		},
		"another context field does not count": {
			template: `parameter: name: *context.name | string`,
		},
		"outside parameter does not count": {
			template: `output: team: *context.custom.team | string`,
		},
		"a template that does not parse": {
			template: `parameter: {`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := contextDefaultedParams(tc.template)
			if tc.want == nil {
				require.Empty(t, got)
				return
			}
			require.Equal(t, tc.want, got)
		})
	}
}

// A parameter defaulted from policy context is optional: an Application-scoped
// policy supplies context.custom when the controller renders. Admission runs
// before any policy, where the key does not exist yet and the default does not
// resolve, so the parameter must not be reported missing.
func TestValidateComponentParamsWithContextCustomDefaults(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate,
		features.EnableCueValidation, true)

	const output = `
output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: context.name}
`
	cases := map[string]struct {
		template  string
		ancestors []inherit.Level
		params    map[string]any
		wantErr   string
	}{
		"a default read from context": {
			template: `parameter: team: *context.custom.team | string`,
		},
		"a nested default": {
			template: `parameter: meta: team: *context.custom.org.team | string`,
		},
		"a typed default": {
			template: `parameter: replicas: *context.custom.replicas | int`,
		},
		// The default is unresolved at admission, so a value only the other
		// branch would refuse gets through; the render, where context.custom is
		// concrete, refuses it.
		"a value of the wrong type for a context default is left to the render": {
			template: `parameter: replicas: *context.custom.replicas | int`,
			params:   map[string]any{"replicas": "three"},
		},
		"a value of the wrong type is still refused without one": {
			template: `parameter: replicas: *3 | int`,
			params:   map[string]any{"replicas": "three"},
			wantErr:  "parameter constraint violation",
		},
		"a required parameter is still required": {
			template: `parameter: team: string`,
			wantErr:  "missing parameters: team",
		},
		// A type on the key collapses `*string | string` to string, so the
		// evaluated schema has no default; the declaration still says policy
		// context supplies it.
		"a key the template types itself": {
			template: `context: custom: team: string
parameter: team: *context.custom.team | string`,
		},
		"a nested key the template types itself": {
			template: `context: custom: org: team: =~"^[a-z]+$"
parameter: meta: team: *context.custom.org.team | string`,
		},
		"a required sibling of a context default is still required": {
			template: `context: custom: team: string
parameter: {
	team: *context.custom.team | string
	image: string
}`,
			wantErr: "missing parameters: image",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if len(tc.ancestors) > 0 {
				withInheritance(t)
			}
			tmpl := tc.template + output
			wl := &Component{
				Name:               "c",
				Type:               "t",
				Params:             tc.params,
				FullTemplate:       &Template{TemplateStr: tmpl, Ancestors: tc.ancestors},
				CapabilityCategory: "CUE",
			}
			if wl.Params == nil {
				wl.Params = map[string]any{}
			}
			app := &Appfile{Name: "app", Namespace: "ns", app: &v1beta1.Application{}}
			ctxData := velaprocess.ContextData{CompName: "c", AppName: "app", Namespace: "ns"}

			err := (&Parser{}).ValidateComponentParams(ctxData, wl, app)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			// The placeholders are admission's alone: the template the
			// controller renders is untouched.
			require.Equal(t, tmpl, wl.FullTemplate.TemplateStr)
		})
	}
}

// Admission runs before any policy fills context.custom, so a template that
// reads it renders a resource that is not concrete there. Every resource is
// handed to the next template as JSON, which used to fail with "marshal error:
// ... undefined field: custom" even when nothing read it.
func TestParser_ValidateCUESchematicAppfileContextCustomWithTraits(t *testing.T) {
	const labelledOutput = `
output: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: labels: team: context.custom.team
	data: key: parameter.value
}
parameter: value: string
`
	const labelledAuxiliary = `
output: {apiVersion: "v1", kind: "ConfigMap", data: key: parameter.value}
outputs: svc: {apiVersion: "v1", kind: "Service", metadata: labels: team: context.custom.team}
parameter: value: string
`
	const concrete = `
output: {apiVersion: "v1", kind: "ConfigMap", data: key: parameter.value}
outputs: svc: {apiVersion: "v1", kind: "Service", metadata: name: "svc"}
parameter: value: string
`
	const levelTrait = `
patch: metadata: annotations: level: "\(parameter.level)"
parameter: level: int & >=1 & <=5
`
	// The second trait of a pair. It reads nothing, so it fails only if what
	// the first trait left behind cannot be handed to it.
	const nextTrait = `patch: metadata: annotations: checked: "yes"`

	type trait struct {
		template string
		params   map[string]any
	}
	appfileWith := func(component string, traits []trait) *Appfile {
		var parsed []*Trait
		for i, tr := range traits {
			// The refused cases expect their error to name "my-trait".
			name := "my-trait"
			if i > 0 {
				name = fmt.Sprintf("next-trait-%d", i)
			}
			parsed = append(parsed, &Trait{
				Name:               name,
				CapabilityCategory: types.CUECategory,
				Template:           tr.template,
				Params:             tr.params,
				engine:             definition.NewTraitAbstractEngine(name),
			})
		}
		return &Appfile{
			Name:      "test-app",
			Namespace: "test-ns",
			ParsedComponents: []*Component{{
				Name:               "my-comp",
				Type:               "labelled-config",
				CapabilityCategory: types.CUECategory,
				Params:             map[string]any{"value": "v"},
				FullTemplate:       &Template{TemplateStr: component},
				engine:             definition.NewWorkloadAbstractEngine("my-comp"),
				Traits:             parsed,
			}},
		}
	}

	cases := map[string]struct {
		component string
		traits    []trait
		wantErr   string
	}{
		"a trait that reads only its own parameter": {
			component: labelledOutput,
			traits:    []trait{{template: levelTrait, params: map[string]any{"level": 3}}},
		},
		"a trait that patches the field the read left open": {
			component: labelledOutput,
			traits: []trait{{
				template: "patch: metadata: labels: team: parameter.team\nparameter: team: string",
				params:   map[string]any{"team": "orders"},
			}},
		},
		"a trait that reads a concrete field through context.output": {
			component: labelledOutput,
			traits:    []trait{{template: `patch: metadata: annotations: copied: context.output.data.key`}},
		},
		"a component auxiliary that reads context.custom": {
			component: labelledAuxiliary,
			traits:    []trait{{template: nextTrait}},
		},
		"a trait patch that reads context.custom, then another trait": {
			component: concrete,
			traits: []trait{
				{template: `patch: metadata: labels: owner: context.custom.owner`},
				{template: nextTrait},
			},
		},
		"a patchOutputs that reads context.custom, then another trait": {
			component: concrete,
			traits: []trait{
				{template: `patchOutputs: svc: metadata: labels: owner: context.custom.owner`},
				{template: nextTrait},
			},
		},
		"a trait output that reads context.custom, then another trait": {
			component: concrete,
			traits: []trait{
				{template: `outputs: extra: {apiVersion: "v1", kind: "Secret", metadata: labels: owner: context.custom.owner}`},
				{template: nextTrait},
			},
		},
		"a trait that conflicts with a concrete field is still refused": {
			component: labelledOutput,
			traits:    []trait{{template: `patch: data: key: "other"`}},
			wantErr:   `cannot evaluate trait "my-trait"`,
		},
		"a trait parameter out of bounds is still refused": {
			component: labelledOutput,
			traits:    []trait{{template: levelTrait, params: map[string]any{"level": 9}}},
			wantErr:   `cannot evaluate trait "my-trait"`,
		},
	}

	for _, gate := range []bool{true, false} {
		t.Run(fmt.Sprintf("EnableCueValidation=%t", gate), func(t *testing.T) {
			featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate,
				features.EnableCueValidation, gate)
			for name, tc := range cases {
				t.Run(name, func(t *testing.T) {
					err := (&Parser{}).ValidateCUESchematicAppfile(context.Background(), appfileWith(tc.component, tc.traits))
					if tc.wantErr == "" {
						require.NoError(t, err)
						return
					}
					require.ErrorContains(t, err, tc.wantErr)
					require.NotContains(t, err.Error(), "undefined field: custom")
				})
			}
		})
	}
}
