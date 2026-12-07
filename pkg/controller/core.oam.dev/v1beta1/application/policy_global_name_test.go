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

package application

import (
	"context"
	"strings"
	"testing"

	monitorContext "github.com/kubevela/pkg/monitor/context"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	common2 "github.com/oam-dev/kubevela/pkg/controller/common"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

const sameNameMessage = "same name as a global policy"

func tenantPolicy(name string, scope v1beta1.PolicyScope, value string) *v1beta1.PolicyDefinition {
	return &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "tenant"},
		Spec: v1beta1.PolicyDefinitionSpec{Scope: scope,
			Schematic: &common.Schematic{CUE: &common.CUE{Template: "parameter: {}\noutput: labels: " + value}}},
	}
}

// sameNameSetup turns both gates on and indexes defs. It returns a client holding them and an
// Application in tenant that lists types.
func sameNameSetup(t *testing.T, types []string, defs ...*v1beta1.PolicyDefinition) (client.Client, *v1beta1.Application) {
	t.Helper()
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableApplicationScopedPolicies, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableGlobalPolicies, true)
	setRolloutDefaults(t, false, false, false)
	useTestPolicyScopeIndex(t)
	builder := fake.NewClientBuilder().WithScheme(newTestScheme(t))
	for _, pd := range defs {
		builder = builder.WithObjects(pd)
		policyScopeIndex.AddOrUpdate(pd)
	}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant"}}
	for _, typ := range types {
		app.Spec.Policies = append(app.Spec.Policies, v1beta1.AppPolicy{Name: typ, Type: typ})
	}
	applicationPolicyCache.InvalidateApplication(app.Namespace, app.Name)
	t.Cleanup(func() { applicationPolicyCache.InvalidateApplication(app.Namespace, app.Name) })
	return builder.Build(), app
}

// tenantCtx resolves definitions in tenant first, as a reconcile of an Application there does.
func tenantCtx() monitorContext.Context {
	return monitorContext.NewTraceContext(util.SetNamespaceInCtx(context.Background(), "tenant"), "test")
}

func applyTransforms(cli client.Client, app *v1beta1.Application) (*AppHandler, error) {
	h := &AppHandler{Client: cli, app: app}
	_, err := h.ApplyApplicationScopeTransforms(tenantCtx(), app.DeepCopy())
	return h, err
}

func renderedLabels(results []RenderedPolicyResult) map[string]string {
	labels, _ := extractRenderedMetadata(results)["labels"].(map[string]string)
	return labels
}

func TestListedPolicyNamedLikeAGlobal(t *testing.T) {
	global := globalPolicy("tags", 1, "parameter: {}\noutput: labels: enforced: \"platform\"")
	tenant := tenantPolicy("tags", v1beta1.ApplicationScope, `enforced: "tenant"`)

	t.Run("refused on a new revision", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"tags"}, global, tenant)
		_, err := applyTransforms(cli, app)
		if err == nil || !strings.Contains(err.Error(), sameNameMessage) || !strings.Contains(err.Error(), "tags") {
			t.Fatalf("expected the listed policy refused, got %v", err)
		}
	})

	t.Run("refused when the stored revision holds the listed policy", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"tags"}, global, tenant)
		rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "tenant"}}
		rev.Spec.Application.Spec = app.Spec
		rev.Spec.PolicyDefinitions = map[string]v1beta1.PolicyDefinition{"tags": *tenant}
		if err := cli.Create(context.Background(), rev); err != nil {
			t.Fatal(err)
		}
		app.Status.LatestRevision = &common.Revision{Name: rev.Name, RevisionHash: "h1"}
		_, err := applyTransforms(cli, app)
		if err == nil || !strings.Contains(err.Error(), sameNameMessage) {
			t.Fatalf("expected the listed policy refused, got %v", err)
		}
	})

	t.Run("refused on a cache hit once a global of that name is added", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"tags"}, tenant)
		if _, err := applyTransforms(cli, app); err != nil {
			t.Fatalf("no global of that name yet: %v", err)
		}
		added := global.DeepCopy()
		added.ResourceVersion = ""
		if err := cli.Create(context.Background(), added); err != nil {
			t.Fatal(err)
		}
		policyScopeIndex.AddOrUpdate(added)
		if _, hit, _, _ := applicationPolicyCache.GetWithReason(app); !hit {
			t.Fatal("expected a cached render for the Application")
		}
		_, err := applyTransforms(cli, app)
		if err == nil || !strings.Contains(err.Error(), sameNameMessage) {
			t.Fatalf("expected the listed policy refused, got %v", err)
		}
	})

	t.Run("refused when the listed revision of that name is not found", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"tags@v9"}, global)
		err := validateNotGlobalPolicy(tenantCtx(), cli, "tags@v9", applicableGlobalPolicyNames(app))
		if err == nil || !strings.Contains(err.Error(), sameNameMessage) {
			t.Fatalf("expected the listed policy refused, got %v", err)
		}
	})

	t.Run("a default-scope policy of that name is refused", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"tags"}, global, tenantPolicy("tags", v1beta1.DefaultScope, `enforced: "tenant"`))
		_, err := applyTransforms(cli, app)
		if err == nil || !strings.Contains(err.Error(), sameNameMessage) {
			t.Fatalf("expected the listed policy refused, got %v", err)
		}
	})

	t.Run("allowed when the Application skips global policies", func(t *testing.T) {
		orig := common2.AllowSkipGlobalPolicies
		t.Cleanup(func() { common2.AllowSkipGlobalPolicies = orig })
		common2.AllowSkipGlobalPolicies = true
		cli, app := sameNameSetup(t, []string{"tags"}, global, tenant)
		app.Annotations = map[string]string{SkipGlobalPoliciesAnnotation: "true"}
		h, err := applyTransforms(cli, app)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := renderedLabels(h.policyResults)["enforced"]; got != "tenant" {
			t.Fatalf("expected the listed policy to render, got %q", got)
		}
	})

	t.Run("allowed when global policies are off", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"tags"}, global, tenant)
		featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableGlobalPolicies, false)
		h, err := applyTransforms(cli, app)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := renderedLabels(h.policyResults)["enforced"]; got != "tenant" {
			t.Fatalf("expected the listed policy to render, got %q", got)
		}
	})
}

func TestRenderKeepsGlobalPolicyDefinitions(t *testing.T) {
	global := globalPolicy("tags", 1, "parameter: {}\noutput: labels: enforced: \"platform\"")
	tenant := tenantPolicy("tags", v1beta1.ApplicationScope, `enforced: "tenant"`)
	extra := tenantPolicy("extra", v1beta1.ApplicationScope, `team: "a"`)
	monCtx := tenantCtx()

	t.Run("a new revision render errors on a listed policy named like a global", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"tags"}, global, tenant)
		h := &AppHandler{Client: cli, app: app}
		_, err := h.renderPoliciesForNewRevision(monCtx, app)
		if err == nil || !strings.Contains(err.Error(), sameNameMessage) {
			t.Fatalf("expected an error, got %v", err)
		}
		if pd := h.applicationScopedPolicyDefs["tags"]; pd == nil || !pd.Spec.Global {
			t.Fatalf("the global definition must not be replaced, got %+v", pd)
		}
	})

	t.Run("a stored revision render errors on a listed policy named like a global", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"tags"}, global, tenant)
		rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "tenant"}}
		rev.Spec.PolicyDefinitions = map[string]v1beta1.PolicyDefinition{"tags": *tenant}
		h := &AppHandler{Client: cli, app: app,
			applicationScopedPolicyDefs: map[string]*v1beta1.PolicyDefinition{"tags": global.DeepCopy()}}
		_, err := h.renderPoliciesFromStoredRevision(monCtx, app, rev)
		if err == nil || !strings.Contains(err.Error(), sameNameMessage) {
			t.Fatalf("expected an error, got %v", err)
		}
		if pd := h.applicationScopedPolicyDefs["tags"]; pd == nil || !pd.Spec.Global {
			t.Fatalf("the global definition must not be replaced, got %+v", pd)
		}
	})

	t.Run("a global and a listed policy of another name both render", func(t *testing.T) {
		cli, app := sameNameSetup(t, []string{"extra"}, global, extra)
		h, err := applyTransforms(cli, app)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if labels := renderedLabels(h.policyResults); labels["enforced"] != "platform" || labels["team"] != "a" {
			t.Fatalf("expected both policies to render, got %v", labels)
		}
		if pd := h.applicationScopedPolicyDefs["tags"]; pd == nil || !pd.Spec.Global || h.applicationScopedPolicyDefs["extra"] == nil {
			t.Fatalf("expected both definitions kept for the revision, got %v", h.applicationScopedPolicyDefs)
		}

		rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "tenant"}}
		rev.Spec.PolicyDefinitions = map[string]v1beta1.PolicyDefinition{"tags": *global, "extra": *extra}
		stored := &AppHandler{Client: cli, app: app}
		results, err := stored.renderPoliciesFromStoredRevision(monCtx, app, rev)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if labels := renderedLabels(results); labels["enforced"] != "platform" || labels["team"] != "a" {
			t.Fatalf("expected both stored policies to render, got %v", labels)
		}
		if pd := stored.applicationScopedPolicyDefs["tags"]; pd == nil || !pd.Spec.Global {
			t.Fatalf("expected the stored global kept, got %v", stored.applicationScopedPolicyDefs)
		}
	})
}
