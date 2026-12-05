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
	"context"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/kubevela/workflow/pkg/cue/model"
	wfprocess "github.com/kubevela/workflow/pkg/cue/process"
	"github.com/stretchr/testify/require"
)

// A real render has nothing to prune, and paying for a walk of every rendered
// resource on every reconcile is the cost this guard exists to avoid.
func TestConcreteForRenderOnlyTouchesAValidation(t *testing.T) {
	cuectx := cuecontext.New()
	v := cuectx.CompileString(`{image: string, replicas: 2}`)
	require.NoError(t, v.Err())

	render := wfprocess.NewContext(wfprocess.ContextData{Ctx: context.Background()})
	require.Equal(t, v, concreteForRender(render, v), "a real render is handed back its own value")

	validation := wfprocess.NewContext(wfprocess.ContextData{
		Ctx: WithValidationRender(context.Background()),
	})
	pruned := concreteForRender(validation, v)
	require.False(t, pruned.LookupPath(cue.ParsePath("image")).Exists(),
		"an unknowable leaf is pruned so the value can be marshalled")
	replicas, err := pruned.LookupPath(cue.ParsePath("replicas")).Int64()
	require.NoError(t, err, "a concrete leaf survives")
	require.Equal(t, int64(2), replicas)
	_, err = pruned.MarshalJSON()
	require.NoError(t, err)
}

// A trait patched into an auxiliary can leave an open leaf, and unifying the
// auxiliary with a pruned copy of itself keeps that leaf: pruning has to replace
// the instance for the auxiliary to marshal.
func TestRepruneAuxiliaryReplacesTheOpenLeaf(t *testing.T) {
	v := cuecontext.New().CompileString(`{apiVersion: "v1", kind: "Service", metadata: name: "svc", spec: port: int}`)
	require.NoError(t, v.Err())
	other, err := model.NewOther(v)
	require.NoError(t, err)

	validation := wfprocess.NewContext(wfprocess.ContextData{Ctx: WithValidationRender(context.Background())})
	require.NoError(t, validation.AppendAuxiliaries(wfprocess.Auxiliary{Ins: other, Name: "svc"}))
	_, auxiliaries := validation.Output()
	require.NoError(t, repruneAuxiliary(validation, auxiliaries, 0))

	_, auxiliaries = validation.Output()
	got := auxiliaries[0].Ins.Value()
	require.False(t, got.LookupPath(cue.ParsePath("spec.port")).Exists(), "the open leaf is gone")
	kind, err := got.LookupPath(cue.ParsePath("kind")).String()
	require.NoError(t, err)
	require.Equal(t, "Service", kind, "and what was concrete stays")
	_, err = got.MarshalJSON()
	require.NoError(t, err)
}

// A rendered output carries label and annotation keys that are not bare CUE
// identifiers, and those keys are what a trait patches against. Pruning the
// non-concrete leaves must not rewrite them.
func TestConcreteForValidationKeepsQuotedKeys(t *testing.T) {
	cuectx := cuecontext.New()
	v := cuectx.CompileString(`{
	metadata: labels: {
		"app.oam.dev/name": "web"
		plain:              "kept"
	}
	spec: replicas: int
}`)
	require.NoError(t, v.Err())

	out, changed := concreteForValidation(v)
	require.True(t, changed, "a non-concrete replicas must be pruned")

	labels := out.LookupPath(cue.ParsePath("metadata.labels"))
	require.NoError(t, labels.Err())

	name := labels.LookupPath(cue.MakePath(cue.Str("app.oam.dev/name")))
	require.True(t, name.Exists(), "a dotted label key must survive the prune")
	got, err := name.String()
	require.NoError(t, err)
	require.Equal(t, "web", got)
}

// The workload output becomes the base a trait patches against. A leaf read from
// context.custom is not knowable at admission, and a zero value in its place
// conflicts with every literal a trait might patch in, refusing an Application
// that renders fine. Leaving it out unifies with anything.
func TestConcreteForValidationLeavesRoomForATraitPatch(t *testing.T) {
	cuectx := cuecontext.New()
	v := cuectx.CompileString(`{
	spec: {
		replicas: 2
		template: spec: containers: [{name: "c", image: string}]
	}
}`)
	require.NoError(t, v.Err())

	out, changed := concreteForValidation(v)
	require.True(t, changed)

	image := out.LookupPath(cue.ParsePath("spec.template.spec.containers[0].image"))
	require.False(t, image.Exists(), "an unknowable leaf is left out, not zeroed")

	replicas, err := out.LookupPath(cue.ParsePath("spec.replicas")).Int64()
	require.NoError(t, err)
	require.EqualValues(t, 2, replicas, "a known value is kept")

	// What the trait render actually does with the base.
	patched := out.Unify(cuectx.CompileString(`{
	spec: template: spec: containers: [{name: "c", image: "nginx"}]
}`))
	require.NoError(t, patched.Err(), "a trait must be able to patch the field")
	require.NoError(t, patched.Validate(cue.Concrete(true)))

	// The engine hands the base to the next template as JSON.
	_, err = out.MarshalJSON()
	require.NoError(t, err, "the base must still marshal")
}

func TestIsValidationRenderWithoutAContext(t *testing.T) {
	var ctx context.Context
	require.False(t, isValidationRender(ctx))
}

// An auxiliary a trait left concrete is kept as it is.
func TestRepruneAuxiliaryKeepsAConcreteAuxiliary(t *testing.T) {
	v := cuecontext.New().CompileString(`{apiVersion: "v1", kind: "Service", metadata: name: "svc"}`)
	require.NoError(t, v.Err())
	other, err := model.NewOther(v)
	require.NoError(t, err)

	validation := wfprocess.NewContext(wfprocess.ContextData{Ctx: WithValidationRender(context.Background())})
	require.NoError(t, validation.AppendAuxiliaries(wfprocess.Auxiliary{Ins: other, Name: "svc"}))
	_, auxiliaries := validation.Output()
	require.NoError(t, repruneAuxiliary(validation, auxiliaries, 0))

	_, auxiliaries = validation.Output()
	require.Same(t, other, auxiliaries[0].Ins)
}

// The caller marshals whatever comes back, so a value with nothing knowable
// still has to come back as something JSON can hold.
func TestConcreteForValidationWithNothingKnowable(t *testing.T) {
	cases := map[string]struct {
		src  string
		want string
	}{
		"a scalar": {src: `string`, want: `{}`},
		"a list":   {src: `[string]`, want: `[]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			v := cuecontext.New().CompileString(tc.src)
			require.NoError(t, v.Err())

			out, changed := concreteForValidation(v)
			require.True(t, changed)
			got, err := out.MarshalJSON()
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(got))
		})
	}
}

// A list unifies by position, so dropping one element would move the rest
// under a trait's patch. One unknowable element drops the whole list.
func TestConcreteForValidationDropsAListWithAnUnknowableElement(t *testing.T) {
	v := cuecontext.New().CompileString(`{args: ["a", string], name: "web"}`)
	require.NoError(t, v.Err())

	out, changed := concreteForValidation(v)
	require.True(t, changed)
	got, err := out.MarshalJSON()
	require.NoError(t, err)
	require.JSONEq(t, `{"name": "web"}`, string(got))
}
