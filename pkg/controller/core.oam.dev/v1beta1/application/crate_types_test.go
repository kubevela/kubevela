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

	monitorContext "github.com/kubevela/pkg/monitor/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// crateTagger is the kit crate's v1 tagger, an Application-scoped policy
// labelling the Application with value.
func crateTagger(value string) *v1beta1.PolicyDefinition {
	return &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:        naming.DefinitionName("kit", "v1", "tagger"),
			Namespace:   oam.SystemDefinitionNamespace,
			Labels:      naming.IdentityLabels("kit", "v1", "tagger"),
			Annotations: map[string]string{naming.AnnoFullNameKey: naming.FullName("kit", "v1", "tagger")},
		},
		Spec: v1beta1.PolicyDefinitionSpec{
			Crate: "kit", APIVersion: "v1", Scope: v1beta1.ApplicationScope,
			Schematic: &common.Schematic{CUE: &common.CUE{Template: `parameter: {}, output: labels: {"v": "` + value + `"}`}},
		},
	}
}

func crateTaggerApp() *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "my-ns"},
		Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{
			{Name: "tag", Type: "kit/v1/tagger", Properties: &runtime.RawExtension{Raw: []byte(`{}`)}},
		}},
	}
}

// renderedLabel is the "v" label the results set, naming the version that rendered.
func renderedLabel(results []RenderedPolicyResult) string {
	for _, r := range results {
		if output, ok := r.Transforms.(*PolicyOutput); ok && output != nil {
			return output.Labels["v"]
		}
	}
	return ""
}

// An Application-scoped policy named in Form 3 is found in the scope index
// and in the revision under its installed name.
func TestAForm3ApplicationScopedPolicyRenders(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableApplicationScopedPolicies, true)
	useTestPolicyScopeIndex(t)
	live := crateTagger("live")
	policyScopeIndex.AddOrUpdate(live)
	cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(live).Build()
	monCtx := monitorContext.NewTraceContext(context.Background(), "test")

	t.Run("for a new revision", func(t *testing.T) {
		app := crateTaggerApp()
		results, err := (&AppHandler{Client: cli, app: app}).renderPoliciesForNewRevision(monCtx, app)
		require.NoError(t, err)
		assert.Equal(t, "live", renderedLabel(results))
	})

	t.Run("from the revision that pinned it", func(t *testing.T) {
		app := crateTaggerApp()
		rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "my-ns"}}
		rev.Spec.PolicyDefinitions = map[string]v1beta1.PolicyDefinition{live.Name: *crateTagger("pinned")}
		results, err := (&AppHandler{Client: cli, app: app}).renderPoliciesFromStoredRevision(monCtx, app, rev)
		require.NoError(t, err)
		assert.Equal(t, "pinned", renderedLabel(results))
	})

	t.Run("as changed since the revision pinned it", func(t *testing.T) {
		app := crateTaggerApp()
		rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "my-ns"}}
		rev.Spec.PolicyDefinitions = map[string]v1beta1.PolicyDefinition{live.Name: *crateTagger("pinned")}
		changed, liveDefs := (&AppHandler{Client: cli, app: app}).changedPolicies(monCtx, app, rev)
		assert.Equal(t, []string{live.Name}, changed)
		assert.NotNil(t, liveDefs[live.Name])
	})
}

// A setting annotation names a crate policy by its installed name, the only
// one a DNS subdomain list can hold.
func TestASettingSelectsAForm3PolicyByItsInstalledName(t *testing.T) {
	app := appWithAnnotations(map[string]string{settingApplyPolicyUpdates.annotation(): "kit-v1-tagger"})
	assert.True(t, policySettingEnabledWith(app, settingApplyPolicyUpdates, "kit/v1/tagger", nil))
	assert.True(t, policySettingEnabledWith(app, settingApplyPolicyUpdates, "kit/v1/tagger@v2", nil))
}

// A trait named in Form 3 dispatches at its definition's stage, whether the
// revision pinned it or it is read from the cluster.
func TestTraitDispatchStageOfAForm3Reference(t *testing.T) {
	late := &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:        naming.DefinitionName("kit", "v1", "late"),
			Namespace:   oam.SystemDefinitionNamespace,
			Labels:      naming.IdentityLabels("kit", "v1", "late"),
			Annotations: map[string]string{naming.AnnoFullNameKey: naming.FullName("kit", "v1", "late")},
		},
		Spec: v1beta1.TraitDefinitionSpec{Crate: "kit", APIVersion: "v1", Stage: v1beta1.PostDispatch},
	}
	cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(late).Build()

	t.Run("pinned in the revision", func(t *testing.T) {
		rev := &v1beta1.ApplicationRevision{}
		rev.Spec.TraitDefinitions = map[string]*v1beta1.TraitDefinition{late.Name: late.DeepCopy()}
		stage, err := getTraitDispatchStage(fake.NewClientBuilder().WithScheme(newTestScheme(t)).Build(), "kit/v1/late", rev, nil)
		require.NoError(t, err)
		assert.Equal(t, PostDispatch, stage)
	})

	t.Run("read from the cluster", func(t *testing.T) {
		for _, traitType := range []string{"kit/v1/late", late.Name} {
			stage, err := getTraitDispatchStage(cli, traitType, &v1beta1.ApplicationRevision{}, nil)
			require.NoError(t, err, traitType)
			assert.Equal(t, PostDispatch, stage, traitType)
		}
	})
}
