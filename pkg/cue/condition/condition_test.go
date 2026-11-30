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

package condition

import (
	"context"
	"errors"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addonScope is KEP-2.33's: parameter and system.apis, no imports, every
// parameter path declared.
func addonScope(t *testing.T) Scope {
	t.Helper()
	schema := cuecontext.New().CompileString(`
installWith: *"vela" | "flux" | "argo"
version:     *"2.5.0" | string
llm?:        bool
`)
	require.NoError(t, schema.Err())
	return Scope{Roots: []string{RootParameter, RootSystem}, Parameters: &schema}
}

func TestExpression(t *testing.T) {
	ctx := context.Background()
	scope := addonScope(t)

	c, err := ParseExpression("dependencies[0] (fluxcd)", `parameter.installWith == "flux"`, scope)
	require.NoError(t, err)
	assert.Equal(t, `parameter.installWith == "flux"`, c.Source)

	got, err := c.Eval(ctx, Inputs{Parameter: map[string]any{"installWith": "flux"}})
	require.NoError(t, err)
	assert.True(t, got)

	got, err = c.Eval(ctx, Inputs{Parameter: map[string]any{"installWith": "vela"}})
	require.NoError(t, err)
	assert.False(t, got)
}

func TestAnUnsetParameterMakesTheConditionFalse(t *testing.T) {
	c, err := ParseExpression("crossplane-llm.cue", `parameter.llm == true`, addonScope(t))
	require.NoError(t, err)
	got, err := c.Eval(context.Background(), Inputs{Parameter: map[string]any{}})
	require.NoError(t, err)
	assert.False(t, got)

	c, err = ParseExpression("negated", `!parameter.llm`, addonScope(t))
	require.NoError(t, err)
	got, err = c.Eval(context.Background(), Inputs{Parameter: map[string]any{}})
	require.NoError(t, err)
	assert.False(t, got, "a term reading an unset parameter is false, negated or not")
}

func TestAnUnsetParameterFalsifiesOnlyItsTerm(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		src  string
		want bool
	}{
		"the other side of an or still counts":    {src: `parameter.installWith == "vela" || parameter.llm`, want: true},
		"an and with an unset term is false":      {src: `parameter.installWith == "vela" && parameter.llm`, want: false},
		"a negated unset term is false, not true": {src: `parameter.installWith == "flux" || !parameter.llm`, want: false},
		"parentheses group terms":                 {src: `(parameter.llm || parameter.installWith == "vela") && true`, want: true},
		"a term reading set and unset is false":   {src: `parameter.installWith == "vela" || (parameter.llm == (parameter.installWith == "vela"))`, want: true},
		"an or of two unset terms is false":       {src: `parameter.llm || !parameter.llm`, want: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := ParseExpression("x", tc.src, addonScope(t))
			require.NoError(t, err)
			got, err := c.Eval(ctx, Inputs{Parameter: map[string]any{}})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestAnUnsetParameterInAFileFalsifiesOnlyItsTerm(t *testing.T) {
	schema := cuecontext.New().CompileString(`major: *2 | 1 | 2
strict?: bool`)
	scope := Scope{Roots: []string{RootParameter, RootContext}, Parameters: &schema}
	f, err := ParseFile("v2/_version.cue", `apiVersion: "v2"
_strict: parameter.strict
enabled: parameter.major == 2 || _strict
`, "enabled", scope)
	require.NoError(t, err)
	got, present, err := f.Eval(context.Background(), Inputs{}, nil)
	require.NoError(t, err)
	assert.True(t, present)
	assert.True(t, got)
}

func TestSystemAPIs(t *testing.T) {
	c, err := ParseExpression("dependencies[1] (envoy-gateway)", `parameter.llm && !system.apis.gateway`, addonScope(t))
	require.NoError(t, err)
	got, err := c.Eval(context.Background(), Inputs{
		Parameter: map[string]any{"llm": true},
		APIs:      map[string]bool{"gateway": false},
	})
	require.NoError(t, err)
	assert.True(t, got)
}

func TestLoadRefusals(t *testing.T) {
	cases := map[string]struct {
		src     string
		scope   func(*testing.T) Scope
		wantErr string
	}{
		"a root outside the scope": {
			src: `context.cluster.kubernetesVersion.minor >= 30`, scope: addonScope,
			wantErr: `dependencies[2] (envoy-gateway): may read only parameter, system; found context`,
		},
		"an undeclared parameter": {
			src: `parameter.verison =~ "^2"`, scope: addonScope,
			wantErr: `dependencies[2] (envoy-gateway): reads parameter.verison, which the parameters do not declare`,
		},
		"an import where none are allowed": {
			src:     `kube.#Get != _|_`,
			scope:   addonScope,
			wantErr: `may read only parameter, system; found kube`,
		},
		"not an expression": {
			src: `parameter.installWith ==`, scope: addonScope,
			wantErr: `dependencies[2] (envoy-gateway): `,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseExpression("dependencies[2] (envoy-gateway)", tc.src, tc.scope(t))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestAnEvaluationErrorNamesTheEntryAndExpression(t *testing.T) {
	c, err := ParseExpression("dependencies[0] (hami)", `parameter.version`, addonScope(t))
	require.NoError(t, err)
	_, err = c.Eval(context.Background(), Inputs{Parameter: map[string]any{"version": "yes"}})
	var ce *Error
	require.True(t, errors.As(err, &ce), "got %v", err)
	assert.Equal(t, "dependencies[0] (hami)", ce.Where)
	assert.Equal(t, "parameter.version", ce.Source)
	assert.Contains(t, err.Error(), `dependencies[0] (hami): if parameter.version: not a bool (found "yes")`)
}

const metadataCUE = `
dependencies: [
	{name: "cert-manager", version: ">=3.0.0"},
	{name: "fluxcd", version: ">=2.3.0", if: parameter.installWith == "flux"},
]
system: conditional: [
	{kubernetes: ">=1.35.0", if: parameter.version =~ "^[^0-9]*2([^0-9]|$)"},
	{api: "argocd", if: parameter.installWith == "argo"},
]
crates: crossplane: lines: [
	{apiVersion: "v1", if: parameter.version =~ "^[^0-9]*1([^0-9]|$)"},
	{apiVersion: "v2", if: parameter.version =~ "^[^0-9]*2([^0-9]|$)"},
]
`

func TestDocumentListsEveryEntryWithoutParameters(t *testing.T) {
	doc, err := ParseDocument("metadata.cue", metadataCUE, addonScope(t))
	require.NoError(t, err)

	var listed []string
	for _, e := range doc.Entries {
		cond := "always"
		if e.Condition != nil {
			cond = e.Condition.Source
		}
		listed = append(listed, e.Path+" | "+cond)
	}
	assert.Equal(t, []string{
		`dependencies[0] | always`,
		`dependencies[1] | parameter.installWith == "flux"`,
		`system.conditional[0] | parameter.version =~ "^[^0-9]*2([^0-9]|$)"`,
		`system.conditional[1] | parameter.installWith == "argo"`,
		`crates.crossplane.lines[0] | parameter.version =~ "^[^0-9]*1([^0-9]|$)"`,
		`crates.crossplane.lines[1] | parameter.version =~ "^[^0-9]*2([^0-9]|$)"`,
	}, listed)
	assert.Equal(t, map[string]any{"name": "fluxcd", "version": ">=2.3.0"}, doc.Entries[1].Fields)
	assert.Equal(t, map[string]any{"apiVersion": "v2"}, doc.Entries[5].Fields)
}

func TestDocumentSelect(t *testing.T) {
	doc, err := ParseDocument("metadata.cue", metadataCUE, addonScope(t))
	require.NoError(t, err)
	applies, err := doc.Select(context.Background(), Inputs{Parameter: map[string]any{"installWith": "vela", "version": "2.5.0"}})
	require.NoError(t, err)
	var paths []string
	for _, e := range applies {
		paths = append(paths, e.Path)
	}
	assert.Equal(t, []string{"dependencies[0]", "system.conditional[0]", "crates.crossplane.lines[1]"}, paths)
}

func TestDocumentEntriesNameTheirConditionInErrors(t *testing.T) {
	_, err := ParseDocument("metadata.cue", `dependencies: [{name: "x", if: parameter.nope}]`, addonScope(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metadata.cue: dependencies[0] (x): reads parameter.nope")
}

// crateScope is a crate control file's: its own parameters, context, system
// and read-only packages.
func crateScope() Scope {
	return Scope{Roots: []string{RootParameter, RootContext, RootSystem}, Imports: []string{"vela/kube"}}
}

func TestFileEvaluatesAFieldWithItsHelpers(t *testing.T) {
	src := `
apiVersion: "v2"
_new: context.cluster.kubernetesVersion.minor >= 30
enabled: _new && parameter.provider == "aws"
`
	f, err := ParseFile("crossplane/v2/_version.cue", src, "enabled", crateScope())
	require.NoError(t, err)
	got, present, err := f.Eval(context.Background(), Inputs{
		Parameter: map[string]any{"provider": "aws"},
		Context:   map[string]any{"cluster": map[string]any{"kubernetesVersion": map[string]any{"minor": 31}}},
	}, nil)
	require.NoError(t, err)
	assert.True(t, present)
	assert.True(t, got)
}

func TestFileWithoutTheFieldIsNotPresent(t *testing.T) {
	f, err := ParseFile("v1/_version.cue", `apiVersion: "v1"`, "enabled", crateScope())
	require.NoError(t, err)
	_, present, err := f.Eval(context.Background(), Inputs{}, nil)
	require.NoError(t, err)
	assert.False(t, present)
}

func TestFileImportsGoThroughTheCompiler(t *testing.T) {
	src := `
import "vela/kube"
_crd: kube.#Get & {$params: resource: {apiVersion: "apiextensions.k8s.io/v1", kind: "CustomResourceDefinition", metadata: name: "gateways.gateway.networking.k8s.io"}}
enabled: _crd.$returns != _|_
`
	f, err := ParseFile("v1/_version.cue", src, "enabled", crateScope())
	require.NoError(t, err)

	_, _, err = f.Eval(context.Background(), Inputs{}, nil)
	require.Error(t, err, "a file with imports needs a compiler")
	assert.Contains(t, err.Error(), "imports vela/kube but no compiler was given")

	var compiled string
	got, present, err := f.Eval(context.Background(), Inputs{}, compilerFunc(func(_ context.Context, src string) (cue.Value, error) {
		compiled = src
		return cuecontext.New().CompileString(`enabled: true`), nil
	}))
	require.NoError(t, err)
	assert.True(t, present && got)
	assert.Contains(t, compiled, `import "vela/kube"`)
}

func TestFileRefusesAnImportOutsideTheScope(t *testing.T) {
	_, err := ParseFile("v1/_version.cue", "import \"vela/http\"\nenabled: true", "enabled", crateScope())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `v1/_version.cue: imports vela/http; allowed: vela/kube`)
}

type compilerFunc func(ctx context.Context, src string) (cue.Value, error)

func (f compilerFunc) CompileString(ctx context.Context, src string) (cue.Value, error) {
	return f(ctx, src)
}

func TestDefaultsFromTheSchemaApply(t *testing.T) {
	c, err := ParseExpression("dependencies[0]", `parameter.installWith == "vela"`, addonScope(t))
	require.NoError(t, err)
	got, err := c.Eval(context.Background(), Inputs{Parameter: map[string]any{}})
	require.NoError(t, err)
	assert.True(t, got, "installWith defaults to vela in the schema")

	_, err = c.Eval(context.Background(), Inputs{Parameter: map[string]any{"installWith": "helm"}})
	require.Error(t, err, "a value the schema refuses is an error, not a quiet false")
	assert.Contains(t, err.Error(), "dependencies[0]: if parameter.installWith == \"vela\": parameter")
}

func TestSystemAPINamesAreChecked(t *testing.T) {
	scope := addonScope(t)
	scope.APIs = []string{"gateway", "argocd"}
	_, err := ParseExpression("dependencies[1]", `!system.apis.gatway`, scope)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reads system.apis.gatway, which is not declared; declared: argocd, gateway")

	_, err = ParseExpression("dependencies[1]", `system.cluster.version != ""`, scope)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reads system.cluster.version; only system.apis.<name> may be read")

	_, err = ParseExpression("dependencies[1]", `!system.apis.gateway`, scope)
	require.NoError(t, err)
}

func TestMapParametersAreDeclaredByTheirPattern(t *testing.T) {
	schema := cuecontext.New().CompileString(`labels: [string]: string`)
	scope := Scope{Roots: []string{RootParameter}, Parameters: &schema}
	c, err := ParseExpression("x", `parameter.labels.team == "a"`, scope)
	require.NoError(t, err)
	got, err := c.Eval(context.Background(), Inputs{Parameter: map[string]any{"labels": map[string]any{"team": "a"}}})
	require.NoError(t, err)
	assert.True(t, got)
}

func TestDocumentStatic(t *testing.T) {
	doc, err := ParseDocument("metadata.cue", `
system: {
	apis: gateway: {group: "gateway.networking.k8s.io", kind: "Gateway"}
	conditional: [{api: "gateway", if: parameter.llm == true}]
}
dependencies: [{name: "cert-manager"}]
`, addonScope(t))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"system": map[string]any{"apis": map[string]any{"gateway": map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway"}}},
	}, doc.Static)
}

// A form places a scenario's hint under what its condition reads.
func TestAnExpressionSaysWhatItReads(t *testing.T) {
	e, err := ParseExpression("when", `parameter.llm && !system.apis.gateway && parameter.install.with == "flux" && parameter.llm`,
		Scope{Roots: []string{RootParameter, RootSystem}, APIs: []string{"gateway"}})
	require.NoError(t, err)
	assert.Equal(t, Reads{Parameters: [][]string{{"install", "with"}, {"llm"}}, APIs: []string{"gateway"}}, e.Reads)
}
