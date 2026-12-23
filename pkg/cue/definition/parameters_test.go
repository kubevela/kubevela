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

package definition

import (
	"testing"

	wfprocess "github.com/kubevela/workflow/pkg/cue/process"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
)

func TestTraitValidateParameters(t *testing.T) {
	const parent = `
outputs: marker: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name + "-marker"
	data: count: "\(parameter.count)"
}
parameter: count: int & >=1 & <=5
`
	// The child declares its own parameters and passes them to the parent.
	const child = `
parameter: replicas: int & >=1 & <=3
$super: properties: count: parameter.replicas
`
	ctx := func() wfprocess.Context {
		return process.NewContext(process.ContextData{AppName: "app", CompName: "cm", Namespace: "ns"})
	}
	validator := func(e AbstractEngine) ParameterValidator {
		v, ok := e.(ParameterValidator)
		require.True(t, ok, "a trait engine judges parameters")
		return v
	}

	t.Run("an out-of-bound value names the parameter", func(t *testing.T) {
		err := validator(NewTraitAbstractEngine("post-label")).ValidateParameters(ctx(), parent, map[string]any{"count": 9})
		require.EqualError(t, err, "validation failed for trait post-label:\n\nParameter errors:\n  parameter.count: invalid value 9 (out of bound <=5)")
	})

	t.Run("a valid value passes", func(t *testing.T) {
		require.NoError(t, validator(NewTraitAbstractEngine("post-label")).ValidateParameters(ctx(), parent, map[string]any{"count": 2}))
	})

	t.Run("a missing required value is left to the render", func(t *testing.T) {
		// Non-concrete is allowed here, as in the component check: a value can
		// still arrive from elsewhere, and the render reports one that does not.
		require.NoError(t, validator(NewTraitAbstractEngine("post-label")).ValidateParameters(ctx(), parent, nil))
	})

	t.Run("a child is judged against its own parameters", func(t *testing.T) {
		engine := NewTraitAbstractEngine("post-replicas", inherit.Level{Name: "post-label", Template: parent})
		err := validator(engine).ValidateParameters(ctx(), child, map[string]any{"replicas": 4})
		require.ErrorContains(t, err, "parameter.replicas: invalid value 4 (out of bound <=3)")
		require.NoError(t, validator(engine).ValidateParameters(ctx(), child, map[string]any{"replicas": 2}))
	})

	t.Run("a template that does not compile on its own is left to the render", func(t *testing.T) {
		require.NoError(t, validator(NewTraitAbstractEngine("broken")).ValidateParameters(ctx(), "outputs: {", map[string]any{"count": 9}))
	})
}
