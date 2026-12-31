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

package configread

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/registry"
)

// fakeReader answers with what it is given, and records what it was asked.
type fakeReader struct {
	get       *GetResult
	list      []ListItem
	template  *TemplateResult
	templates []Template
	err       error

	namespace, consumer string
}

func (f *fakeReader) asked(ctx context.Context, namespace string) {
	f.namespace = namespace
	f.consumer, _ = velaconfig.ConsumerNamespaceFrom(ctx)
}

func (f *fakeReader) Get(ctx context.Context, in GetVars) (*GetResult, error) {
	f.asked(ctx, in.Namespace)
	return f.get, f.err
}

func (f *fakeReader) List(ctx context.Context, in ListVars) ([]ListItem, error) {
	f.asked(ctx, in.Namespace)
	return f.list, f.err
}

func (f *fakeReader) Template(ctx context.Context, in GetVars) (*TemplateResult, error) {
	f.asked(ctx, in.Namespace)
	return f.template, f.err
}

func (f *fakeReader) Templates(ctx context.Context, in TemplatesVars) ([]Template, error) {
	f.asked(ctx, in.Namespace)
	return f.templates, f.err
}

func use(t *testing.T, r Reader) {
	t.Helper()
	old := registry.Snapshot()
	t.Cleanup(func() { registry.Restore(old) })
	registry.Restore(registry.RegistrySnapshot{})
	if r != nil {
		registry.RegisterAs[Reader](r)
	}
}

func inApp() context.Context {
	return renderscope.WithAppNamespace(context.Background(), "team-a")
}

// calls are the four functions, by name.
var calls = map[string]func(ctx context.Context, namespace string) error{
	"Get": func(ctx context.Context, ns string) error {
		_, err := Get(ctx, &GetParams{Params: GetVars{Name: "db", Namespace: ns}})
		return err
	},
	"List": func(ctx context.Context, ns string) error {
		_, err := List(ctx, &ListParams{Params: ListVars{Namespace: ns}})
		return err
	},
	"Template": func(ctx context.Context, ns string) error {
		_, err := GetConfigTemplate(ctx, &GetParams{Params: GetVars{Name: "db", Namespace: ns}})
		return err
	},
	"Templates": func(ctx context.Context, ns string) error {
		_, err := ListConfigTemplates(ctx, &TemplatesParams{Params: TemplatesVars{Namespace: ns}})
		return err
	},
}

func TestNamespaceAndConsumer(t *testing.T) {
	defaults := map[string]string{"Get": "team-a", "List": "team-a", "Template": "vela-system", "Templates": "vela-system"}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			f := &fakeReader{}
			use(t, f)
			require.NoError(t, call(inApp(), ""))
			require.Equal(t, defaults[name], f.namespace)
			require.Equal(t, "team-a", f.consumer)

			require.NoError(t, call(inApp(), "team-b"))
			require.Equal(t, "team-b", f.namespace)
			require.Equal(t, "team-a", f.consumer, "decided for the Application, whatever namespace it names")
		})
	}
}

func TestRefusals(t *testing.T) {
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			use(t, &fakeReader{err: errors.New("the API server is away")})
			require.ErrorContains(t, call(inApp(), "team-b"), "the API server is away")

			use(t, nil)
			require.ErrorContains(t, call(inApp(), "team-b"), "nothing reads Configs")

			required := renderscope.ScopeRequired()
			t.Cleanup(func() { renderscope.SetScopeRequired(required) })
			f := &fakeReader{}
			use(t, f)
			renderscope.SetScopeRequired(true)
			require.ErrorContains(t, call(context.Background(), "team-b"), "outside an Application")
			require.Empty(t, f.namespace, "refused before anything is read")
			renderscope.SetScopeRequired(false)
			require.NoError(t, call(context.Background(), "team-b"))
		})
	}

	use(t, &fakeReader{})
	_, err := Get(inApp(), &GetParams{})
	require.ErrorContains(t, err, "name is required")
	_, err = GetConfigTemplate(inApp(), &GetParams{})
	require.ErrorContains(t, err, "name is required")
	require.ErrorContains(t, calls["List"](context.Background(), ""), "namespace is required outside an Application")
}

func TestMissingIsNotFound(t *testing.T) {
	use(t, &fakeReader{})
	got, err := Get(inApp(), &GetParams{Params: GetVars{Name: "db"}})
	require.NoError(t, err)
	require.False(t, got.Returns.Found)
	require.Equal(t, "db", got.Returns.Name)
	require.Equal(t, "team-a", got.Returns.Namespace)
	require.NotNil(t, got.Returns.Properties)
	require.NotNil(t, got.Returns.Outputs)

	tmpl, err := GetConfigTemplate(inApp(), &GetParams{Params: GetVars{Name: "db"}})
	require.NoError(t, err)
	require.Equal(t, TemplateResult{Template: Template{Name: "db", Namespace: "vela-system"}}, tmpl.Returns)
}

func TestReadsReturnWhatTheReaderFound(t *testing.T) {
	use(t, &fakeReader{
		get:      &GetResult{Found: true, Summary: Summary{Name: "db", Properties: map[string]any{"url": "x"}}},
		template: &TemplateResult{Found: true, Template: Template{Name: "db", Scope: "system"}},
	})
	got, err := Get(inApp(), &GetParams{Params: GetVars{Name: "db"}})
	require.NoError(t, err)
	require.True(t, got.Returns.Found)
	require.Equal(t, map[string]any{"url": "x"}, got.Returns.Properties)
	tmpl, err := GetConfigTemplate(inApp(), &GetParams{Params: GetVars{Name: "db"}})
	require.NoError(t, err)
	require.True(t, tmpl.Returns.Found)
	require.Equal(t, "system", tmpl.Returns.Scope)
}

func TestListsAreSortedByName(t *testing.T) {
	use(t, &fakeReader{
		list:      []ListItem{{Summary: Summary{Name: "b"}}, {Summary: Summary{Name: "a"}, Sensitive: true}},
		templates: []Template{{Name: "d"}, {Name: "c"}},
	})
	got, err := List(inApp(), &ListParams{})
	require.NoError(t, err)
	require.Equal(t, []ListItem{
		{Summary: Summary{Name: "a", Properties: map[string]any{}}, Sensitive: true},
		{Summary: Summary{Name: "b", Properties: map[string]any{}}},
	}, got.Returns.Configs)
	tmpls, err := ListConfigTemplates(inApp(), &TemplatesParams{})
	require.NoError(t, err)
	require.Equal(t, []Template{{Name: "c"}, {Name: "d"}}, tmpls.Returns.Templates)

	use(t, &fakeReader{})
	got, err = List(inApp(), &ListParams{})
	require.NoError(t, err)
	require.NotNil(t, got.Returns.Configs, "a template can range over an empty list")
}
