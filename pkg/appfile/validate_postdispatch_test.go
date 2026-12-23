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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
)

// postDispatchTestAppfile returns an Appfile with one component carrying one
// CUE trait named label at the given stage.
func postDispatchTestAppfile(stage v1beta1.StageType, template string, params map[string]any) *Appfile {
	return &Appfile{
		Name:      "app",
		Namespace: "ns",
		ParsedComponents: []*Component{{
			Name:               "cm",
			Type:               "worker",
			CapabilityCategory: types.CUECategory,
			Params:             map[string]any{"image": "nginx"},
			FullTemplate: &Template{TemplateStr: `
parameter: image: string
output: {apiVersion: "v1", kind: "ConfigMap", data: image: parameter.image}
`},
			engine: definition.NewWorkloadAbstractEngine("cm"),
			Traits: []*Trait{{
				Name:               "label",
				CapabilityCategory: types.CUECategory,
				Template:           template,
				Params:             params,
				FullTemplate: &Template{TraitDefinition: &v1beta1.TraitDefinition{
					Spec: v1beta1.TraitDefinitionSpec{Stage: stage},
				}},
				engine: definition.NewTraitAbstractEngine("label"),
			}},
		}},
	}
}

// Admission does not render PostDispatch traits, but checks their parameters.
func TestValidateCUESchematicAppfilePostDispatchTraitParams(t *testing.T) {
	const countTemplate = `
outputs: marker: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name + "-marker"
	data: count: "\(parameter.count)"
}
parameter: {
	count: int & >=1 & <=5
}
`
	// Reads the live workload's status, which does not exist at admission.
	const readsOutputStatus = `
outputs: marker: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name + "-marker"
	data: {
		replicas: "\(context.output.status.readyReplicas)"
		count:    "\(parameter.count)"
	}
}
parameter: {
	count: int & >=1 & <=5
}
`
	// Calls a provider, which admission has no cluster read for.
	const callsProvider = `
import "vela/kube"

existing: kube.#Get & {$params: resource: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "y"}}}
outputs: marker: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name + "-marker"
	data: {
		seen:  existing.$returns.data.k
		count: "\(parameter.count)"
	}
}
parameter: {
	count: int & >=1 & <=5
}
`
	cases := []struct {
		name     string
		template string
		params   map[string]any
		wantErr  []string
	}{
		{
			name:     "an out-of-bound value is refused",
			template: countTemplate,
			params:   map[string]any{"count": 9},
			wantErr: []string{
				`cannot evaluate trait "label"`,
				"validation failed for trait label:",
				"Parameter errors:",
				"parameter.count: invalid value 9 (out of bound <=5)",
			},
		},
		{
			name:     "a value of the wrong type is refused",
			template: countTemplate,
			params:   map[string]any{"count": "three"},
			wantErr:  []string{`cannot evaluate trait "label"`, "parameter.count"},
		},
		{
			name:     "a valid value is accepted",
			template: countTemplate,
			params:   map[string]any{"count": 3},
		},
		{
			name:     "an output reading the live workload does not stop a valid value",
			template: readsOutputStatus,
			params:   map[string]any{"count": 3},
		},
		{
			name:     "an output reading the live workload does not hide an invalid value",
			template: readsOutputStatus,
			params:   map[string]any{"count": 9},
			wantErr:  []string{"parameter.count: invalid value 9 (out of bound <=5)"},
		},
		{
			name:     "a template with a provider call accepts a valid value",
			template: callsProvider,
			params:   map[string]any{"count": 3},
		},
		{
			name:     "a template with a provider call refuses an invalid value",
			template: callsProvider,
			params:   map[string]any{"count": 0},
			wantErr:  []string{"parameter.count: invalid value 0 (out of bound >=1)"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			af := postDispatchTestAppfile(v1beta1.PostDispatch, tc.template, tc.params)
			err := (&Parser{}).ValidateCUESchematicAppfile(context.Background(), af)
			if len(tc.wantErr) == 0 {
				assert.NoError(t, err)
				return
			}
			if assert.Error(t, err) {
				for _, want := range tc.wantErr {
					assert.Contains(t, err.Error(), want)
				}
			}
		})
	}
}

// The parameter check gives the same message as the render of a
// default-stage trait.
func TestPostDispatchParamErrorMatchesDefaultStage(t *testing.T) {
	const tmpl = `
outputs: marker: {apiVersion: "v1", kind: "ConfigMap", data: count: "\(parameter.count)"}
parameter: count: int & >=1 & <=5
`
	run := func(stage v1beta1.StageType) error {
		af := postDispatchTestAppfile(stage, tmpl, map[string]any{"count": 9})
		return (&Parser{}).ValidateCUESchematicAppfile(context.Background(), af)
	}
	post, def := run(v1beta1.PostDispatch), run(v1beta1.DefaultDispatch)
	if assert.Error(t, post) && assert.Error(t, def) {
		assert.Equal(t, def.Error(), post.Error())
	}
}

// A crate or addon component renders a placeholder at admission, so its
// default-stage traits are not evaluated there, but PostDispatch trait
// parameters still are.
func TestPostDispatchParamsCheckedOnPlaceholderComponents(t *testing.T) {
	const tmpl = `
outputs: marker: {apiVersion: "v1", kind: "ConfigMap", data: count: "\(parameter.count)"}
parameter: count: int & >=1 & <=5
`
	for _, typ := range []string{"crate", "addon"} {
		t.Run(typ, func(t *testing.T) {
			af := postDispatchTestAppfile(v1beta1.PostDispatch, tmpl, map[string]any{"count": 9})
			af.ParsedComponents[0].Type = typ
			require.True(t, rendersPlaceholderDuringValidation(af.ParsedComponents[0]))
			err := (&Parser{}).ValidateCUESchematicAppfile(context.Background(), af)
			assert.ErrorContains(t, err, "parameter.count: invalid value 9 (out of bound <=5)")

			af = postDispatchTestAppfile(v1beta1.PostDispatch, tmpl, map[string]any{"count": 3})
			af.ParsedComponents[0].Type = typ
			assert.NoError(t, (&Parser{}).ValidateCUESchematicAppfile(context.Background(), af))
		})
	}
}
