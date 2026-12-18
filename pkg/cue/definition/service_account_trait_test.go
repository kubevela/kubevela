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
	"os"
	"testing"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
)

// shippedTraitTemplate is the template block of a trait shipped in
// vela-templates/definitions/internal/trait.
func shippedTraitTemplate(t *testing.T, name string) string {
	t.Helper()
	path := "../../../vela-templates/definitions/internal/trait/" + name + ".cue"
	src, err := os.ReadFile(path)
	require.NoError(t, err)
	f, err := parser.ParseFile(path, src, parser.ParseComments)
	require.NoError(t, err)
	for _, d := range f.Decls {
		field, ok := d.(*ast.Field)
		if !ok {
			continue
		}
		if label, _, _ := ast.LabelName(field.Label); label != "template" {
			continue
		}
		s, ok := field.Value.(*ast.StructLit)
		require.True(t, ok)
		out, err := format.Node(&ast.File{Decls: s.Elts})
		require.NoError(t, err)
		return string(out)
	}
	t.Fatalf("%s has no template", path)
	return ""
}

// renderServiceAccount renders the shipped service-account trait on a
// Deployment for an Application in namespace.
func renderServiceAccount(t *testing.T, namespace string, privileges []interface{}) error {
	t.Helper()
	return renderServiceAccountIn(t, context.Background(), namespace, privileges)
}

func renderServiceAccountIn(t *testing.T, goCtx context.Context, namespace string, privileges []interface{}) error {
	t.Helper()
	return renderServiceAccountPlaced(t, goCtx, namespace, namespace, privileges)
}

// renderServiceAccountPlaced renders the trait for an Application in appNamespace whose
// component is placed in namespace.
func renderServiceAccountPlaced(t *testing.T, goCtx context.Context, appNamespace, namespace string, privileges []interface{}) error {
	t.Helper()
	ctx := process.NewContext(process.ContextData{
		Ctx:             goCtx,
		AppName:         "shop",
		CompName:        "web",
		Namespace:       namespace,
		AppNamespace:    appNamespace,
		AppRevisionName: "shop-v1",
	})
	workload := `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: name: context.name
	spec: template: spec: containers: [{name: "web", image: "shop:1.0"}]
}`
	require.NoError(t, NewWorkloadAbstractEngine("webservice").Complete(ctx, workload, map[string]interface{}{}))
	return NewTraitAbstractEngine("service-account").Complete(ctx, shippedTraitTemplate(t, "service-account"),
		map[string]interface{}{"name": "shop-reader", "create": true, "privileges": privileges})
}

// Outside vela-system, the trait's refusals are errors by default.
func TestServiceAccountTraitRefusesRoleVerbsByDefault(t *testing.T) {
	require.Equal(t, legacy.Off, LegacyServiceAccountRoleVerbs, "off by default")
	err := renderServiceAccount(t, "shop", []interface{}{
		map[string]interface{}{"verbs": []interface{}{"get", "bind"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{"roles"}},
	})
	require.ErrorContains(t, err, "the bind verb may not be granted to a ServiceAccount in namespace shop")
	require.ErrorContains(t, err, "--legacy-service-account-role-verbs=audit or on")
	require.NoError(t, renderServiceAccount(t, "shop", []interface{}{
		map[string]interface{}{"verbs": []interface{}{"get"}, "apiGroups": []interface{}{""}, "resources": []interface{}{"configmaps"}},
	}), "an ordinary rule renders")
}

// With --legacy-service-account-role-verbs=audit, such a rule still renders as written, and
// each one is reported against the Application; on renders it silently.
func TestServiceAccountTraitGrantsRefusedVerbsInAuditAndOn(t *testing.T) {
	prev := LegacyServiceAccountRoleVerbs
	t.Cleanup(func() { LegacyServiceAccountRoleVerbs = prev })
	refused := []interface{}{
		map[string]interface{}{"verbs": []interface{}{"get", "bind"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{"roles"}},
		map[string]interface{}{"verbs": []interface{}{"*"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{"users"}},
	}
	LegacyServiceAccountRoleVerbs = legacy.Audit
	app := legacytest.Application("shop", "shop")
	ctx, rec := legacytest.WithApplication(context.Background(), app)
	before := testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagServiceAccountRoleVerbs))
	require.NoError(t, renderServiceAccountIn(t, ctx, "shop", refused))
	require.Equal(t, before+2, testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagServiceAccountRoleVerbs)), "each rule is counted")
	got := rec.On(app)
	require.Len(t, got, 2)
	require.Contains(t, got[0], "the bind verb may not be granted to a ServiceAccount in namespace shop")
	require.Contains(t, got[1], "the * verb may not be granted on users")
	require.Contains(t, got[0], "--legacy-service-account-role-verbs=audit")

	LegacyServiceAccountRoleVerbs = legacy.On
	require.NoError(t, renderServiceAccountIn(t, ctx, "shop", refused))
	require.Equal(t, before+2, testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagServiceAccountRoleVerbs)), "silently")
	require.Len(t, rec.On(app), 2)
}

// An error under a name that is not a --legacy-* flag here is always an error.
func TestLegacyErrsUnderAnUnknownFlagAreErrors(t *testing.T) {
	ctx := process.NewContext(process.ContextData{AppName: "shop", CompName: "web", Namespace: "shop", AppRevisionName: "shop-v1"})
	require.NoError(t, NewWorkloadAbstractEngine("webservice").Complete(ctx, `output: {apiVersion: "v1", kind: "ConfigMap"}`, map[string]interface{}{}))
	err := NewTraitAbstractEngine("t").Complete(ctx, `legacyErrs: "no-such-flag": ["refused as written"]`, map[string]interface{}{})
	require.ErrorContains(t, err, "refused as written")
}

// The rule follows the Application's namespace, not where its component is placed.
func TestServiceAccountTraitJudgesTheApplicationsNamespace(t *testing.T) {
	bind := []interface{}{
		map[string]interface{}{"verbs": []interface{}{"bind"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{"roles"}},
	}
	require.ErrorContains(t, renderServiceAccountPlaced(t, context.Background(), "shop", "vela-system", bind),
		"the bind verb may not be granted", "a tenant Application placed into vela-system")
	require.NoError(t, renderServiceAccountPlaced(t, context.Background(), "vela-system", "shop", bind),
		"a vela-system Application placed elsewhere")
}

// A trait that extends service-account renders with the parent's refusals, as the parent would.
func TestServiceAccountTraitRefusalsReachATraitExtendingIt(t *testing.T) {
	require.Equal(t, legacy.Off, LegacyServiceAccountRoleVerbs, "off by default")
	ctx := process.NewContext(process.ContextData{
		AppName: "shop", CompName: "web", Namespace: "shop", AppNamespace: "shop", AppRevisionName: "shop-v1",
	})
	require.NoError(t, NewWorkloadAbstractEngine("webservice").Complete(ctx, `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: name: context.name
	spec: template: spec: containers: [{name: "web", image: "shop:1.0"}]
}`, map[string]interface{}{}))
	child := `
parameter: {
	name: string
	privileges: [...{...}]
}
$super: properties: {name: parameter.name, create: true, privileges: parameter.privileges}
`
	engine := NewTraitAbstractEngine("team-service-account",
		inherit.Level{Name: "service-account", Template: shippedTraitTemplate(t, "service-account")})
	params := map[string]interface{}{"name": "shop-reader", "privileges": []interface{}{
		map[string]interface{}{"scope": "namespace", "verbs": []interface{}{"get", "bind"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{"roles"}},
	}}
	err := engine.Complete(ctx, child, params)
	require.ErrorContains(t, err, "the bind verb may not be granted to a ServiceAccount in namespace shop")
	require.ErrorContains(t, err, "--legacy-service-account-role-verbs=audit or on")

	prev := LegacyServiceAccountRoleVerbs
	t.Cleanup(func() { LegacyServiceAccountRoleVerbs = prev })
	LegacyServiceAccountRoleVerbs = legacy.Audit
	before := testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagServiceAccountRoleVerbs))
	require.NoError(t, engine.Complete(ctx, child, params))
	require.Equal(t, before+1, testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagServiceAccountRoleVerbs)), "counted once")
}
