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
	"os"
	"testing"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/stretchr/testify/require"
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
	ctx := process.NewContext(process.ContextData{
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
	for _, verb := range []string{"escalate", "bind", "impersonate"} {
		privileges := []interface{}{map[string]interface{}{
			"verbs": []interface{}{"get", verb}, "apiGroups": []interface{}{"rbac.authorization.k8s.io"}, "resources": []interface{}{"roles"},
		}}
		err := renderServiceAccount(t, "shop", privileges)
		require.ErrorContains(t, err, "the "+verb+" verb may not be granted to a ServiceAccount in namespace shop")
		require.NoError(t, renderServiceAccount(t, "vela-system", privileges), "vela-system may grant %s", verb)
	}
}

func TestServiceAccountTraitGrantsOrdinaryVerbsOutsideVelaSystem(t *testing.T) {
	require.NoError(t, renderServiceAccount(t, "shop", []interface{}{map[string]interface{}{
		"verbs": []interface{}{"get", "list"}, "apiGroups": []interface{}{""}, "resources": []interface{}{"configmaps"},
	}}))
}

func TestServiceAccountTraitRefusesTheStarVerbOnRolesAndIdentitiesOutsideVelaSystem(t *testing.T) {
	for _, resource := range []string{"*", "roles", "clusterroles", "users", "groups", "serviceaccounts", "uids", "userextras/scopes"} {
		privileges := []interface{}{map[string]interface{}{
			"verbs": []interface{}{"*"}, "apiGroups": []interface{}{"*"}, "resources": []interface{}{resource},
		}}
		err := renderServiceAccount(t, "shop", privileges)
		require.ErrorContains(t, err, "the * verb may not be granted on "+resource+" to a ServiceAccount in namespace shop")
		require.NoError(t, renderServiceAccount(t, "vela-system", privileges), "vela-system may grant * on %s", resource)
	}
}

func TestServiceAccountTraitGrantsTheStarVerbOnOtherResourcesOutsideVelaSystem(t *testing.T) {
	require.NoError(t, renderServiceAccount(t, "shop", []interface{}{map[string]interface{}{
		"verbs": []interface{}{"*"}, "apiGroups": []interface{}{""}, "resources": []interface{}{"configmaps", "pods"},
	}}))
}
