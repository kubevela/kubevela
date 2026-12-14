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

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/sources"
)

const pruneScopeWorkload = `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: annotations: image: parameter.image
	spec: replicas: parameter.replicas
}
parameter: {
	image:    string
	replicas: *1 | int
}
`

// mustBeTwo conflicts with the workload's defaulted replicas when it sees
// them: it tells a kept default (refused) from a pruned one (admitted).
const mustBeTwo = `
replicas: context.output.spec.replicas & 2
patch: metadata: labels: checked: "yes"
parameter: {}
`

func pruneScopeComponent(name string, image interface{}) *Component {
	return &Component{
		Name: name, Type: "worker", CapabilityCategory: types.CUECategory,
		Params:       map[string]interface{}{"image": image},
		FullTemplate: &Template{TemplateStr: pruneScopeWorkload},
		engine:       definition.NewWorkloadAbstractEngine(name),
		Traits: []*Trait{{
			Name: "must-be-two", CapabilityCategory: types.CUECategory, Params: map[string]interface{}{},
			Template: mustBeTwo, engine: definition.NewTraitAbstractEngine("must-be-two"),
		}},
	}
}

// Whether a validation prunes is decided per component: one component whose
// properties carry a type (a typed source expression) leaves the others
// rendering as a real render does, their defaults kept.
func TestPruneIsScopedToTheTypedComponent(t *testing.T) {
	validate := func(components ...*Component) error {
		af := &Appfile{Name: "app", Namespace: "default", ParsedComponents: components}
		return NewApplicationParser(nil).ValidateCUESchematicAppfile(context.Background(), af)
	}

	t.Run("untyped alone: its default is kept, and the trait sees it", func(t *testing.T) {
		err := validate(pruneScopeComponent("b", "nginx"))
		require.Error(t, err)
		require.Contains(t, err.Error(), "must-be-two")
	})
	t.Run("typed: its default is pruned with the rest", func(t *testing.T) {
		require.NoError(t, validate(pruneScopeComponent("a", sources.CUEType("string"))))
	})
	t.Run("typed then untyped: the untyped one still keeps its default", func(t *testing.T) {
		err := validate(pruneScopeComponent("a", sources.CUEType("string")), pruneScopeComponent("b", "nginx"))
		require.Error(t, err)
		require.Contains(t, err.Error(), "must-be-two")
	})
}
