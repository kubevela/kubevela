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

	"github.com/stretchr/testify/require"
	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
)

// hiddenDefinitions answers access reviews: every definition may be read except those named.
type hiddenDefinitions struct {
	client.Client
	hidden map[string]bool
}

func (c *hiddenDefinitions) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if sar, ok := obj.(*authv1.SubjectAccessReview); ok {
		sar.Status.Allowed = !c.hidden[sar.Spec.ResourceAttributes.Name]
		return nil
	}
	return c.Client.Create(ctx, obj, opts...)
}

// A requester refused the definitions an Application names learns nothing more about them: not
// whether they exist, nor what they apply to or render. Only the refusal comes back.
func TestARefusedRequesterGetsOnlyTheRefusal(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.ValidateDefinitionPermissions, true)
	deployment := common.WorkloadTypeDescriptor{Type: "deployments.apps"}
	handler := func(objects ...client.Object) *ValidatingHandler {
		scheme := readKindsScheme()
		require.NoError(t, authv1.AddToScheme(scheme))
		cli := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(appliesToRESTMapper()).WithObjects(objects...).Build()
		return &ValidatingHandler{Client: &hiddenDefinitions{Client: cli, hidden: map[string]bool{"vault-scaler": true, "vault-box": true}}}
	}
	installed := handler(
		appliesToComponentDef("webservice", deployment),
		appliesToComponentDef("vault-box", deployment),
		appliesToTraitDef("vault-scaler", "statefulsets.apps"),
		appliesToTraitDef("sts-only", "statefulsets.apps"),
	)
	missing := handler(
		appliesToComponentDef("webservice", deployment),
		appliesToTraitDef("sts-only", "statefulsets.apps"),
	)

	soundness := func(t *testing.T, h *ValidatingHandler, app *v1beta1.Application) field.ErrorList {
		errs, warnings := h.validateSoundness(context.Background(), app, nil, requestBy("tenant"))
		require.Empty(t, warnings)
		return errs
	}
	onlyRefusals := func(t *testing.T, errs field.ErrorList) {
		t.Helper()
		require.NotEmpty(t, errs)
		for _, e := range errs {
			require.Equal(t, field.ErrorTypeForbidden, e.Type, "%s: %s", e.Field, e.Detail)
		}
	}

	for name, app := range map[string]*v1beta1.Application{
		"hidden trait on a component it does not apply to":   appliesToApp(component("web", "webservice", "vault-scaler")),
		"hidden component under a trait that does not apply": appliesToApp(component("box", "vault-box", "sts-only")),
	} {
		t.Run(name, func(t *testing.T) {
			whenInstalled := soundness(t, installed, app)
			onlyRefusals(t, whenInstalled)
			require.Equal(t, soundness(t, missing, app), whenInstalled, "the same answer whether the definition exists or not")
		})
	}

	t.Run("on update", func(t *testing.T) {
		old := appliesToApp(component("web", "webservice"))
		app := appliesToApp(component("web", "webservice", "vault-scaler"))
		errs, _ := installed.ValidateUpdate(context.Background(), app, old, requestBy("tenant"))
		onlyRefusals(t, errs)
		missingErrs, _ := missing.ValidateUpdate(context.Background(), app, old, requestBy("tenant"))
		require.Equal(t, missingErrs, errs)
	})

	t.Run("nor whether the refused definition installs anything", func(t *testing.T) {
		featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableAddonComponent, true)
		vault := func(extends string) *ValidatingHandler {
			def := appliesToComponentDef("vault-box", deployment)
			def.Spec.Extends = extends
			return handler(appliesToComponentDef("webservice", deployment), def)
		}
		app := appliesToApp(component("box", "vault-box"))
		wrapper := soundness(t, vault("addon"), app)
		onlyRefusals(t, wrapper)
		require.Equal(t, soundness(t, vault(""), app), wrapper)
	})

	t.Run("a permitted requester still sees the content errors", func(t *testing.T) {
		app := appliesToApp(component("web", "webservice", "sts-only"))
		errs := soundness(t, installed, app)
		require.Len(t, errs, 1)
		require.Equal(t, field.ErrorTypeInvalid, errs[0].Type)
		require.Contains(t, errs[0].Detail, "statefulsets.apps")
	})

	t.Run("a type that does not resolve is no refusal", func(t *testing.T) {
		app := appliesToApp(component("web", "webservice", "sts-only"), component("bad", "a/b"))
		errs := soundness(t, installed, app)
		var details []string
		for _, e := range errs {
			require.NotEqual(t, field.ErrorTypeForbidden, e.Type, "%s: %s", e.Field, e.Detail)
			details = append(details, e.Detail)
		}
		require.Contains(t, strings.Join(details, "\n"), "statefulsets.apps", "the content checks still run")
	})

}
