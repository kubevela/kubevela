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

package cuex

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// The report of a gated read names the Application namespace and the definition that relies on
// the flag, so an operator can find it, and so the audit log is throttled per definition.
func TestGatedReadNamesTheDefinition(t *testing.T) {
	prev := LegacyWorkloadReadProviders
	LegacyWorkloadReadProviders = legacy.Off
	t.Cleanup(func() { LegacyWorkloadReadProviders = prev })
	calls := 0
	fn := gatedRead("kube", "#Get", cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
		calls++
		return v, nil
	}))
	ctx := renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
		renderscope.DefinitionRef{Kind: "ComponentDefinition", Name: "web", Namespace: "vela-system"})

	_, err := fn.Call(ctx, cuecontext.New().CompileString(`{}`))
	require.ErrorContains(t, err, "kube.#Get is not available in component, trait or policy templates")
	require.ErrorContains(t, err, "ComponentDefinition web (namespace vela-system)")
	require.ErrorContains(t, err, "for an Application in team-a")

	_, err = fn.Call(context.Background(), cuecontext.New().CompileString(`{}`))
	require.ErrorContains(t, err, "kube.#Get is not available in component, trait or policy templates", "no scope recorded")
	require.Zero(t, calls, "a refused read never reaches the provider")

	LegacyWorkloadReadProviders = legacy.On
	_, err = fn.Call(ctx, cuecontext.New().CompileString(`{}`))
	require.NoError(t, err)
	require.Equal(t, 1, calls, "with the legacy behaviour kept, the read reaches the provider")
}
