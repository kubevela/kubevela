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

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
)

// A PostDispatch trait is not rendered at admission, but its parameters are
// judged there (kubevela/kubevela#8085).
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
		stage    v1beta1.StageType
		template string
		params   map[string]any
		wantErr  []string
	}{
		{
			name:     "an out-of-bound value is refused",
			stage:    v1beta1.PostDispatch,
			template: countTemplate,
			params:   map[string]any{"count": 9},
			wantErr: []string{
				`cannot evaluate trait "post-label"`,
				"validation failed for trait post-label:",
				"Parameter errors:",
				"parameter.count: invalid value 9 (out of bound <=5)",
			},
		},
		{
			name:     "a value of the wrong type is refused",
			stage:    v1beta1.PostDispatch,
			template: countTemplate,
			params:   map[string]any{"count": "three"},
			wantErr:  []string{`cannot evaluate trait "post-label"`, "parameter.count"},
		},
		{
			name:     "a valid value is accepted",
			stage:    v1beta1.PostDispatch,
			template: countTemplate,
			params:   map[string]any{"count": 3},
		},
		{
			name:     "an output reading the live workload does not stop a valid value",
			stage:    v1beta1.PostDispatch,
			template: readsOutputStatus,
			params:   map[string]any{"count": 3},
		},
		{
			name:     "an output reading the live workload does not hide an invalid value",
			stage:    v1beta1.PostDispatch,
			template: readsOutputStatus,
			params:   map[string]any{"count": 9},
			wantErr:  []string{"parameter.count: invalid value 9 (out of bound <=5)"},
		},
		{
			name:     "a template with a provider call accepts a valid value",
			stage:    v1beta1.PostDispatch,
			template: callsProvider,
			params:   map[string]any{"count": 3},
		},
		{
			name:     "a template with a provider call refuses an invalid value",
			stage:    v1beta1.PostDispatch,
			template: callsProvider,
			params:   map[string]any{"count": 0},
			wantErr:  []string{"parameter.count: invalid value 0 (out of bound >=1)"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			af := &Appfile{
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
						Name:               "post-label",
						CapabilityCategory: types.CUECategory,
						Template:           tc.template,
						Params:             tc.params,
						FullTemplate: &Template{TraitDefinition: &v1beta1.TraitDefinition{
							Spec: v1beta1.TraitDefinitionSpec{Stage: tc.stage},
						}},
						engine: definition.NewTraitAbstractEngine("post-label"),
					}},
				}},
			}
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

// The parameter check reports the same message the full render of a
// default-stage trait does, so users see one format whatever the stage.
func TestPostDispatchParamErrorMatchesDefaultStage(t *testing.T) {
	const tmpl = `
outputs: marker: {apiVersion: "v1", kind: "ConfigMap", data: count: "\(parameter.count)"}
parameter: count: int & >=1 & <=5
`
	run := func(stage v1beta1.StageType) error {
		af := &Appfile{
			Name: "app", Namespace: "ns",
			ParsedComponents: []*Component{{
				Name: "cm", Type: "worker", CapabilityCategory: types.CUECategory,
				Params:       map[string]any{"image": "nginx"},
				FullTemplate: &Template{TemplateStr: "parameter: image: string\noutput: {apiVersion: \"v1\", kind: \"ConfigMap\"}\n"},
				engine:       definition.NewWorkloadAbstractEngine("cm"),
				Traits: []*Trait{{
					Name: "label", CapabilityCategory: types.CUECategory,
					Template: tmpl, Params: map[string]any{"count": 9},
					FullTemplate: &Template{TraitDefinition: &v1beta1.TraitDefinition{
						Spec: v1beta1.TraitDefinitionSpec{Stage: stage},
					}},
					engine: definition.NewTraitAbstractEngine("label"),
				}},
			}},
		}
		return (&Parser{}).ValidateCUESchematicAppfile(context.Background(), af)
	}
	post, def := run(v1beta1.PostDispatch), run(v1beta1.DefaultDispatch)
	if assert.Error(t, post) && assert.Error(t, def) {
		assert.Equal(t, def.Error(), post.Error())
	}
}
