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

	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// The refusal, and in audit the log line, name the definition that calls a gated read and the
// Application it renders for, so the log is throttled per definition and says which one relies
// on the flag.
func TestGatedReadDetailNamesTheDefinition(t *testing.T) {
	called := false
	fn := gatedRead("kube", "#Get", cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
		called = true
		return v, nil
	}))
	ctx := renderscope.With(context.Background(), renderscope.Scope{AppNamespace: "team-b",
		Definition: renderscope.DefinitionRef{Kind: "TraitDefinition", Name: "reader", Namespace: "team-a"}})
	_, err := fn.Call(ctx, cuecontext.New().CompileString("{}"))
	require.ErrorContains(t, err, "kube.#Get is not available in component, trait or default-scope policy templates: "+
		"TraitDefinition reader (namespace team-a) calls it for an Application in team-b")
	require.False(t, called)

	_, err = fn.Call(context.Background(), cuecontext.New().CompileString("{}"))
	require.ErrorContains(t, err, "kube.#Get is not available in component, trait or default-scope policy templates; ", "no scope recorded")
}
