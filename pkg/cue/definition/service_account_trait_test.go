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
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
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
	ctx := process.NewContext(process.ContextData{
		Ctx:             goCtx,
		AppName:         "shop",
		CompName:        "web",
		Namespace:       namespace,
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

func TestServiceAccountTraitRefusesEscalateBindImpersonateOutsideVelaSystem(t *testing.T) {
	require.Equal(t, legacy.Audit, LegacyServiceAccountRoleVerbs, "audit by default on this release line")
	prev := LegacyServiceAccountRoleVerbs
	t.Cleanup(func() { LegacyServiceAccountRoleVerbs = prev })
	LegacyServiceAccountRoleVerbs = legacy.Off
	for verb, resources := range map[string][]string{
		"escalate":    {"roles", "clusterroles", "*"},
		"bind":        {"roles", "clusterroles", "*"},
		"impersonate": {"users", "groups", "serviceaccounts", "uids", "userextras/scopes", "*"},
	} {
		for _, resource := range resources {
			for _, scope := range []string{"namespace", "cluster"} {
				privileges := []interface{}{map[string]interface{}{
					"verbs": []interface{}{"get", verb}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{resource}, "scope": scope,
				}}
				err := renderServiceAccount(t, "shop", privileges)
				require.ErrorContains(t, err, "the "+verb+" verb may not be granted on "+resource+" to a ServiceAccount in namespace shop", scope)
				require.NoError(t, renderServiceAccount(t, "vela-system", privileges), "vela-system may grant %s on %s", verb, resource)
			}
		}
	}
}

// escalate, bind and impersonate act only on roles and identities; on any other resource they
// grant nothing, so such a rule renders as written.
func TestServiceAccountTraitGrantsEscalateBindImpersonateOnOtherResources(t *testing.T) {
	require.NoError(t, renderServiceAccount(t, "shop", []interface{}{
		map[string]interface{}{"verbs": []interface{}{"get", "bind", "escalate"}, "apiGroups": []interface{}{""}, "resources": []interface{}{"configmaps"}},
		map[string]interface{}{"verbs": []interface{}{"impersonate"}, "apiGroups": []interface{}{"rbac.authorization.k8s.io"}, "resources": []interface{}{"roles"}},
		map[string]interface{}{"verbs": []interface{}{"get"}, "nonResourceURLs": []interface{}{"/healthz"}, "scope": "cluster"},
	}))
}

func TestServiceAccountTraitGrantsOrdinaryVerbsOutsideVelaSystem(t *testing.T) {
	require.NoError(t, renderServiceAccount(t, "shop", []interface{}{map[string]interface{}{
		"verbs": []interface{}{"get", "list"}, "apiGroups": []interface{}{""}, "resources": []interface{}{"configmaps"},
	}}))
}

func TestServiceAccountTraitRefusesTheStarVerbOnRolesAndIdentitiesOutsideVelaSystem(t *testing.T) {
	prev := LegacyServiceAccountRoleVerbs
	t.Cleanup(func() { LegacyServiceAccountRoleVerbs = prev })
	LegacyServiceAccountRoleVerbs = legacy.Off
	for _, resource := range []string{"*", "roles", "clusterroles", "users", "groups", "serviceaccounts", "uids", "userextras/scopes"} {
		privileges := []interface{}{map[string]interface{}{
			"verbs": []interface{}{"*"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{resource},
		}}
		err := renderServiceAccount(t, "shop", privileges)
		require.ErrorContains(t, err, "the * verb may not be granted on "+resource+" to a ServiceAccount in namespace shop")
		require.NoError(t, renderServiceAccount(t, "vela-system", privileges), "vela-system may grant * on %s", resource)

		privileges[0].(map[string]interface{})["scope"] = "cluster"
		require.ErrorContains(t, renderServiceAccount(t, "shop", privileges), "the * verb may not be granted on "+resource, "a ClusterRole too")
	}
}

func TestServiceAccountTraitGrantsTheStarVerbOnOtherResourcesOutsideVelaSystem(t *testing.T) {
	require.NoError(t, renderServiceAccount(t, "shop", []interface{}{map[string]interface{}{
		"verbs": []interface{}{"*"}, "apiGroups": []interface{}{""}, "resources": []interface{}{"configmaps", "pods"},
	}}))
}

// With --legacy-service-account-role-verbs=audit, such a rule still renders as written, and
// each one is reported against the Application.
func TestServiceAccountTraitGrantsRefusedVerbsInAudit(t *testing.T) {
	prev := LegacyServiceAccountRoleVerbs
	t.Cleanup(func() { LegacyServiceAccountRoleVerbs = prev })
	LegacyServiceAccountRoleVerbs = legacy.Audit
	app := legacytest.Application("shop", "shop")
	ctx, rec := legacytest.WithApplication(context.Background(), app)
	before := testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagServiceAccountRoleVerbs))
	require.NoError(t, renderServiceAccountIn(t, ctx, "shop", []interface{}{
		map[string]interface{}{"verbs": []interface{}{"get", "bind"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{"roles"}},
		map[string]interface{}{"verbs": []interface{}{"*"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{"users"}, "scope": "cluster"},
	}))
	require.Equal(t, before+2, testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagServiceAccountRoleVerbs)), "each rule is counted")
	got := rec.On(app)
	require.Len(t, got, 2)
	require.Contains(t, got[0], "the bind verb may not be granted on roles to a ServiceAccount in namespace shop")
	require.Contains(t, got[1], "the * verb may not be granted on users")
	require.Contains(t, got[0], "--legacy-service-account-role-verbs=audit")

	require.NoError(t, renderServiceAccountIn(t, ctx, "shop", []interface{}{map[string]interface{}{
		"verbs": []interface{}{"get"}, "apiGroups": []interface{}{""}, "resources": []interface{}{"configmaps"},
	}}))
	require.Len(t, rec.On(app), 2, "an ordinary rule is not reported")
}

// An error under a name that is not a --legacy-* flag here is always an error.
func TestLegacyErrsUnderAnUnknownFlagAreErrors(t *testing.T) {
	ctx := process.NewContext(process.ContextData{AppName: "shop", CompName: "web", Namespace: "shop", AppRevisionName: "shop-v1"})
	require.NoError(t, NewWorkloadAbstractEngine("webservice").Complete(ctx, `output: {apiVersion: "v1", kind: "ConfigMap"}`, map[string]interface{}{}))
	err := NewTraitAbstractEngine("t").Complete(ctx, `legacyErrs: "no-such-flag": ["refused as written"]`, map[string]interface{}{})
	require.ErrorContains(t, err, "refused as written")
}

// A legacyErrs field that is not a list of strings under each flag name is an error, whatever
// the flags say, and the error does not quote the field's value.
func TestAMalformedLegacyErrsIsAnError(t *testing.T) {
	ctx := process.NewContext(process.ContextData{AppName: "shop", CompName: "web", Namespace: "shop", AppRevisionName: "shop-v1"})
	require.NoError(t, NewWorkloadAbstractEngine("webservice").Complete(ctx, `output: {apiVersion: "v1", kind: "ConfigMap"}`, map[string]interface{}{}))
	err := NewTraitAbstractEngine("t").Complete(ctx, `legacyErrs: "service-account-role-verbs": [{token: "s3cr3t"}]`, map[string]interface{}{})
	require.ErrorContains(t, err, "malformed legacyErrs")
	require.NotContains(t, err.Error(), "s3cr3t")
	for _, tmpl := range []string{`legacyErrs: null`, `legacyErrs: "service-account-role-verbs": null`,
		`legacyErrs: "service-account-role-verbs": [null]`, `legacyErrs: ["x"]`} {
		require.ErrorContains(t, NewTraitAbstractEngine("t").Complete(ctx, tmpl, map[string]interface{}{}), "malformed legacyErrs", tmpl)
	}
	require.NoError(t, NewTraitAbstractEngine("t").Complete(ctx, `legacyErrs: "service-account-role-verbs": []`, map[string]interface{}{}), "an empty list refuses nothing")
	require.NoError(t, NewTraitAbstractEngine("t").Complete(ctx, `legacyErrs: {}`, map[string]interface{}{}), "nor does an empty struct")

	err = NewWorkloadAbstractEngine("w").Complete(ctx, `output: {apiVersion: "v1", kind: "ConfigMap"}
legacyErrs: "no-such-flag": ["refused as written"]`, map[string]interface{}{})
	require.ErrorContains(t, err, "refused as written", "a component template's legacyErrs is read too")
}

// The rule follows the Application's namespace, not where its component is placed.
func TestServiceAccountTraitJudgesTheApplicationsNamespace(t *testing.T) {
	prev := LegacyServiceAccountRoleVerbs
	t.Cleanup(func() { LegacyServiceAccountRoleVerbs = prev })
	LegacyServiceAccountRoleVerbs = legacy.Off
	bind := []interface{}{
		map[string]interface{}{"verbs": []interface{}{"bind"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{"roles"}},
	}
	placed := func(appNamespace string) context.Context {
		return renderscope.WithAppNamespace(context.Background(), appNamespace)
	}
	require.ErrorContains(t, renderServiceAccountIn(t, placed("shop"), "vela-system", bind),
		"the bind verb may not be granted", "a tenant Application placed into vela-system")
	require.NoError(t, renderServiceAccountIn(t, placed("vela-system"), "shop", bind),
		"a vela-system Application placed elsewhere")
}
