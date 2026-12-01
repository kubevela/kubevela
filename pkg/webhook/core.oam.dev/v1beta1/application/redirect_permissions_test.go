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
	"testing"

	"github.com/stretchr/testify/require"
	authenticationv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// crateComponentReplacing is the crate-backed ComponentDefinition
// crate/apiVersion/name in vela-system, declaring it replaces olds.
func crateComponentReplacing(t *testing.T, crate, apiVersion, name string, olds ...string) *v1beta1.ComponentDefinition {
	t.Helper()
	labels, value, err := naming.ReplacesStamp(olds)
	require.NoError(t, err)
	for k, v := range naming.IdentityLabels(crate, apiVersion, name) {
		labels[k] = v
	}
	cd := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{
		Name: naming.DefinitionName(crate, apiVersion, name), Namespace: oam.SystemDefinitionNamespace, Labels: labels,
		Annotations: map[string]string{naming.AnnoReplacesKey: value, naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)},
	}}
	cd.Spec.Crate, cd.Spec.APIVersion = crate, apiVersion
	return cd
}

// reviewingHandler is a ValidatingHandler over objs whose SubjectAccessReviews
// allow exactly the resource/namespace/name keys in allowed.
func reviewingHandler(t *testing.T, allowed map[string]bool, objs ...client.Object) *ValidatingHandler {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	require.NoError(t, authv1.AddToScheme(scheme))
	base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return &ValidatingHandler{Client: interceptor.NewClient(base, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if sar, ok := obj.(*authv1.SubjectAccessReview); ok {
				a := sar.Spec.ResourceAttributes
				sar.Status.Allowed = allowed[a.Resource+"/"+a.Namespace+"/"+a.Name]
				return nil
			}
			return c.Create(ctx, obj, opts...)
		},
	})}
}

func requestBy(username string) admission.Request {
	var req admission.Request
	req.UserInfo = authenticationv1.UserInfo{Username: username}
	return req
}

func TestPermitDefinitionSaysARefusedTypeIsRedirected(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.ValidateDefinitionPermissions, true)

	t.Run("a crate-backed replacement is named by its crate reference", func(t *testing.T) {
		h := reviewingHandler(t, nil, crateComponentReplacing(t, "kserve", "v1", "inference", "kserve-inference"))
		errs := h.ValidateDefinitionPermissions(context.Background(), appNaming("team-a", "kserve-inference"), requestBy("bob"))
		require.Len(t, errs, 1)
		require.Equal(t, `spec.components[0].type: Forbidden: type "kserve-inference" is redirected to "kserve/v1/inference", which user "bob" cannot get`, errs[0].Error())
	})

	t.Run("a plain replacement is named by its name", func(t *testing.T) {
		h := reviewingHandler(t, nil, replacingComponent(t, "inference-next", "kserve-inference"))
		errs := h.ValidateDefinitionPermissions(context.Background(), appNaming("team-a", "kserve-inference"), requestBy("bob"))
		require.Len(t, errs, 1)
		require.Equal(t, `spec.components[0].type: Forbidden: type "kserve-inference" is redirected to "inference-next", which user "bob" cannot get`, errs[0].Error())
	})

	t.Run("a permitted redirect is admitted", func(t *testing.T) {
		h := reviewingHandler(t, map[string]bool{"componentdefinitions/vela-system/kserve-v1-inference": true},
			crateComponentReplacing(t, "kserve", "v1", "inference", "kserve-inference"))
		require.Empty(t, h.ValidateDefinitionPermissions(context.Background(), appNaming("team-a", "kserve-inference"), requestBy("bob")))
	})

	t.Run("a type named directly keeps its refusal", func(t *testing.T) {
		h := reviewingHandler(t, nil, componentDef(oam.SystemDefinitionNamespace, "webservice", ""))
		errs := h.ValidateDefinitionPermissions(context.Background(), appNaming("team-a", "webservice"), requestBy("bob"))
		require.Len(t, errs, 1)
		require.Equal(t, `spec.components[0].type: Forbidden: user "bob" cannot get ComponentDefinition "webservice" in namespace "team-a" or "vela-system"`, errs[0].Error())
	})
}
