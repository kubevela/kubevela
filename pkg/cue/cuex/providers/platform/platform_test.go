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

package platform

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/registry"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// fakeCatalogue answers with what it is given, and records the namespace asked.
type fakeCatalogue struct {
	defs   []Definition
	def    *DefinitionResult
	crates []Crate
	err    error

	namespace string
}

func (f *fakeCatalogue) Definitions(_ context.Context, in DefinitionsVars) ([]Definition, error) {
	f.namespace = in.Namespace
	return f.defs, f.err
}

func (f *fakeCatalogue) Definition(_ context.Context, in DefinitionVars) (*DefinitionResult, error) {
	f.namespace = in.Namespace
	return f.def, f.err
}

func (f *fakeCatalogue) Crates(context.Context) ([]Crate, error) { return f.crates, f.err }

func use(t *testing.T, c Catalogue) {
	t.Helper()
	old := registry.Snapshot()
	t.Cleanup(func() { registry.Restore(old) })
	registry.Restore(registry.RegistrySnapshot{})
	if c != nil {
		registry.RegisterAs[Catalogue](c)
	}
}

func serve(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) {
	t.Helper()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
	old, grants := singleton.KubeClient.Get(), renderscope.DefaultGrants
	singleton.KubeClient.Set(cli)
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { singleton.KubeClient.Set(old); renderscope.DefaultGrants = grants })
}

func TestMain(m *testing.M) {
	singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(common.Scheme).Build())
	m.Run()
}

// from is a render in team-a of a definition installed in namespace.
func from(namespace string) context.Context {
	return renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
		renderscope.DefinitionRef{Kind: "ComponentDefinition", Name: "offer", Namespace: namespace})
}

func addon(name string, phase oamcommon.ApplicationPhase, healthy bool) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "addon-" + name, Namespace: oam.SystemDefinitionNamespace, Labels: map[string]string{
			oam.LabelAddonName: name, oam.LabelAddonVersion: "1.0.0", oam.LabelAddonRegistry: "KubeVela"}},
		Status: oamcommon.AppStatus{Phase: phase, Services: []oamcommon.ApplicationComponentStatus{{Name: name, Healthy: healthy}}},
	}
}

// calls are the package's functions, by the name a refusal gives.
var calls = map[string]func(ctx context.Context) error{
	"#Info": func(ctx context.Context) error { _, err := GetInfo(ctx, &NoParams{}); return err },
	"#Definitions": func(ctx context.Context) error {
		_, err := ListDefinitions(ctx, &DefinitionsParams{Params: DefinitionsVars{Type: "trait"}})
		return err
	},
	"#Definition": func(ctx context.Context) error {
		_, err := GetDefinition(ctx, &DefinitionParams{Params: DefinitionVars{Type: "trait", Name: "scaler"}})
		return err
	},
	"#Addons": func(ctx context.Context) error { _, err := ListAddons(ctx, &NoParams{}); return err },
	"#Addon": func(ctx context.Context) error {
		_, err := GetAddon(ctx, &AddonParams{Params: AddonVars{Name: "fluxcd"}})
		return err
	},
	"#Crates": func(ctx context.Context) error { _, err := ListCrates(ctx, &NoParams{}); return err },
}

func TestOnlyPlatformDefinitionsMayCall(t *testing.T) {
	use(t, &fakeCatalogue{})
	serve(t, interceptor.Funcs{})
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, call(from(oam.SystemDefinitionNamespace)))
			require.ErrorContains(t, call(from("team-a")), "vela/platform "+name)
		})
	}
}

func TestReadFailuresAreErrors(t *testing.T) {
	use(t, &fakeCatalogue{err: errors.New("the API server is away")})
	serve(t, interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
		return errors.New("the API server is away")
	}})
	for name, call := range calls {
		if name == "#Info" {
			continue
		}
		require.ErrorContains(t, call(from(oam.SystemDefinitionNamespace)), "the API server is away", name)
	}
	use(t, nil)
	for _, name := range []string{"#Definitions", "#Definition", "#Crates"} {
		require.ErrorContains(t, calls[name](from(oam.SystemDefinitionNamespace)), "nothing reads the installed definitions", name)
	}
}

func TestDefinitions(t *testing.T) {
	ctx := from(oam.SystemDefinitionNamespace)
	cat := &fakeCatalogue{defs: []Definition{{Name: "scaler"}}, def: &DefinitionResult{Found: true, Definition: Definition{Name: "scaler"}}}
	use(t, cat)
	serve(t, interceptor.Funcs{})

	list, err := ListDefinitions(ctx, &DefinitionsParams{Params: DefinitionsVars{Type: "trait"}})
	require.NoError(t, err)
	require.Equal(t, cat.defs, list.Returns.Definitions)
	require.Equal(t, oam.SystemDefinitionNamespace, cat.namespace)
	_, err = ListDefinitions(ctx, &DefinitionsParams{Params: DefinitionsVars{Type: "trait", Namespace: "team-a"}})
	require.NoError(t, err)
	require.Equal(t, "team-a", cat.namespace, "the Application's own namespace")

	cat.namespace = ""
	_, err = ListDefinitions(ctx, &DefinitionsParams{Params: DefinitionsVars{Type: "trait", Namespace: "team-b"}})
	require.ErrorContains(t, err, "team-b")
	_, err = GetDefinition(ctx, &DefinitionParams{Params: DefinitionVars{Type: "trait", Name: "scaler", Namespace: "team-b"}})
	require.ErrorContains(t, err, "team-b")
	_, err = ListDefinitions(ctx, &DefinitionsParams{Params: DefinitionsVars{Type: "gizmo"}})
	require.ErrorContains(t, err, `unknown definition type "gizmo"`)
	_, err = GetDefinition(ctx, &DefinitionParams{Params: DefinitionVars{Type: "trait"}})
	require.ErrorContains(t, err, "name is required")
	require.Empty(t, cat.namespace, "refused before anything is read")

	_, err = ListDefinitions(context.Background(), &DefinitionsParams{Params: DefinitionsVars{Type: "trait", Namespace: "team-b"}})
	require.NoError(t, err, "the CLI reads with the user's own access")

	one, err := GetDefinition(ctx, &DefinitionParams{Params: DefinitionVars{Type: "trait", Name: "scaler"}})
	require.NoError(t, err)
	require.True(t, one.Returns.Found)
	require.NotNil(t, one.Returns.Required)
	cat.def = nil
	one, err = GetDefinition(ctx, &DefinitionParams{Params: DefinitionVars{Type: "trait", Name: "nope"}})
	require.NoError(t, err)
	require.False(t, one.Returns.Found)
	require.Equal(t, "nope", one.Returns.Name)
	require.Equal(t, oam.SystemDefinitionNamespace, one.Returns.Namespace)
	require.NotNil(t, one.Returns.Labels)
}

func TestAddons(t *testing.T) {
	ctx := from(oam.SystemDefinitionNamespace)
	unnamed := addon("", oamcommon.ApplicationRunning, true)
	unnamed.Name = "not-an-addon"
	serve(t, interceptor.Funcs{}, addon("velaux", oamcommon.ApplicationRunning, true), addon("fluxcd", oamcommon.ApplicationUnhealthy, false), unnamed)
	flux := Addon{Name: "fluxcd", Version: "1.0.0", Registry: "KubeVela", Phase: "unhealthy"}

	list, err := ListAddons(ctx, &NoParams{})
	require.NoError(t, err)
	require.Equal(t, []Addon{flux, {Name: "velaux", Version: "1.0.0", Registry: "KubeVela", Phase: "running", Healthy: true}}, list.Returns.Addons)

	one, err := GetAddon(ctx, &AddonParams{Params: AddonVars{Name: "fluxcd"}})
	require.NoError(t, err)
	require.Equal(t, AddonResult{Addon: flux, Found: true}, one.Returns)
	one, err = GetAddon(ctx, &AddonParams{Params: AddonVars{Name: "nope"}})
	require.NoError(t, err)
	require.False(t, one.Returns.Found)
	require.Equal(t, "nope", one.Returns.Name)
	_, err = GetAddon(ctx, &AddonParams{})
	require.ErrorContains(t, err, "name is required")

	serve(t, interceptor.Funcs{List: func(_ context.Context, _ client.WithWatch, list client.ObjectList, _ ...client.ListOption) error {
		list.SetContinue("more")
		return nil
	}})
	_, err = ListAddons(ctx, &NoParams{})
	require.ErrorContains(t, err, fmt.Sprintf("more than %d addons", MaxListItems))
}

func TestCrates(t *testing.T) {
	ctx := from(oam.SystemDefinitionNamespace)
	cat := &fakeCatalogue{crates: make([]Crate, MaxListItems)}
	use(t, cat)
	got, err := ListCrates(ctx, &NoParams{})
	require.NoError(t, err)
	require.Len(t, got.Returns.Crates, MaxListItems)
	cat.crates = append(cat.crates, Crate{})
	_, err = ListCrates(ctx, &NoParams{})
	require.ErrorContains(t, err, fmt.Sprintf("more than %d crates", MaxListItems))
}
