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

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	"github.com/kubevela/workflow/pkg/cue/process"
	wfprovidertypes "github.com/kubevela/workflow/pkg/providers/types"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/scopeconfine"
	"github.com/oam-dev/kubevela/pkg/workflow/providers"
)

// A tenant-tier step that applies a component the Application does not have, or patches one
// it has, gets no dispatch marks from a system definition's grant. The Application's own
// components, and every component a platform step applies, keep them.
func TestTenantStepAppliesNoGrantedMarks(t *testing.T) {
	stepCtx := func(stepType, ns string) context.Context {
		pCtx := process.NewContext(process.ContextData{})
		pCtx.PushData("stepName", "s")
		ctx := wfprovidertypes.WithRuntimeParams(context.Background(), wfprovidertypes.RuntimeParams{ProcessContext: pCtx})
		ctx = renderscope.WithAppNamespace(ctx, "team-a")
		steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "s", Type: stepType}}}
		return providers.WithStepDefinitions(ctx, providers.NewStepDefinitions(steps, map[string]*v1beta1.WorkflowStepDefinition{
			stepType: {ObjectMeta: metav1.ObjectMeta{Name: stepType, Namespace: ns}},
		}))
	}
	tenant, platform := stepCtx("mine", "team-a"), stepCtx("deploy-ish", "vela-system")
	props := func(raw string) *runtime.RawExtension { return &runtime.RawExtension{Raw: []byte(raw)} }
	af := &appfile.Appfile{Components: []common.ApplicationComponent{{Name: "widget", Type: "crate"},
		{Name: "shop", Type: "crate", Properties: props(`{"a":1,"b":"x"}`),
			Traits: []common.ApplicationTrait{{Type: "scaler", Properties: props(`{"replicas":2}`)}}},
		{Name: "big", Type: "crate", Properties: props(`{"n":9007199254740992}`)},
		{Name: "fed", Type: "crate", Inputs: workflowv1alpha1.StepInputs{{From: "addr", ParameterKey: "url"}}}}}
	patch := cuecontext.New().CompileString(`spec: components: []`)
	marked := func() *types.ComponentManifest {
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion("core.oam.dev/v1beta1")
		obj.SetKind("Application")
		obj.SetName("crate-widget")
		obj.SetNamespace("vela-system")
		scopeconfine.MarkSystemNamespace("team-a", obj)
		return &types.ComponentManifest{ComponentOutput: obj}
	}
	isMarked := func(m *types.ComponentManifest) bool {
		_, ok := m.ComponentOutput.GetAnnotations()[scopeconfine.AnnotationClusterScopedGrant]
		return ok
	}
	for name, tc := range map[string]struct {
		ctx       context.Context
		comp      common.ApplicationComponent
		patcher   *cue.Value
		cluster   string
		namespace string
		keeps     bool
	}{
		"a tenant step applying the Application's own component": {tenant, common.ApplicationComponent{Name: "widget", Type: "crate"}, nil, "", "", true},
		"a tenant step applying a component of its own":          {tenant, common.ApplicationComponent{Name: "other", Type: "crate"}, nil, "", "", false},
		"a tenant step changing the type":                        {tenant, common.ApplicationComponent{Name: "widget", Type: "addon"}, nil, "", "", false},
		"a tenant step applying the Application's own component as written": {tenant, common.ApplicationComponent{Name: "shop", Type: "crate",
			Properties: props(`{"b": "x", "a": 1}`), Traits: []common.ApplicationTrait{{Type: "scaler", Properties: props(`{"replicas": 2}`)}}}, nil, "", "", true},
		"a tenant step changing the properties": {tenant, common.ApplicationComponent{Name: "shop", Type: "crate",
			Properties: props(`{"a":2,"b":"x"}`), Traits: []common.ApplicationTrait{{Type: "scaler", Properties: props(`{"replicas":2}`)}}}, nil, "", "", false},
		"a tenant step changing a number beyond float64's precision": {tenant, common.ApplicationComponent{Name: "big", Type: "crate",
			Properties: props(`{"n":9007199254740993}`)}, nil, "", "", false},
		"a tenant step applying a component with a large number as written": {tenant, common.ApplicationComponent{Name: "big", Type: "crate",
			Properties: props(`{"n": 9007199254740992}`)}, nil, "", "", true},
		"a tenant step changing a trait": {tenant, common.ApplicationComponent{Name: "shop", Type: "crate",
			Properties: props(`{"a":1,"b":"x"}`), Traits: []common.ApplicationTrait{{Type: "scaler", Properties: props(`{"replicas":3}`)}}}, nil, "", "", false},
		"a tenant step dropping the traits": {tenant, common.ApplicationComponent{Name: "shop", Type: "crate",
			Properties: props(`{"a":1,"b":"x"}`)}, nil, "", "", false},
		"a tenant step patching the Application's component": {tenant, common.ApplicationComponent{Name: "widget", Type: "crate"}, &patch, "", "", false},
		"a platform step applying a component of its own":    {platform, common.ApplicationComponent{Name: "other", Type: "crate"}, &patch, "", "", true},
		"outside any step": {context.Background(), common.ApplicationComponent{Name: "other", Type: "crate"}, nil, "", "", true},
		"a tenant step applying the Application's own component on another cluster":     {tenant, common.ApplicationComponent{Name: "widget", Type: "crate"}, nil, "east", "", false},
		"a tenant step applying the Application's own component into another namespace": {tenant, common.ApplicationComponent{Name: "widget", Type: "crate"}, nil, "", "team-b", false},
		"a tenant step applying the Application's own component on the hub":             {tenant, common.ApplicationComponent{Name: "widget", Type: "crate"}, nil, "local", "", true},
		"a platform step applying a component on another cluster":                       {platform, common.ApplicationComponent{Name: "other", Type: "crate"}, nil, "east", "team-b", true},
		"a tenant step applying a component with the same inputs": {tenant, common.ApplicationComponent{Name: "fed", Type: "crate",
			Inputs: workflowv1alpha1.StepInputs{{From: "addr", ParameterKey: "url"}}}, nil, "", "", true},
		"a tenant step changing the inputs": {tenant, common.ApplicationComponent{Name: "fed", Type: "crate",
			Inputs: workflowv1alpha1.StepInputs{{From: "secret", ParameterKey: "url"}}}, nil, "", "", false},
	} {
		m := marked()
		unmarkForTenantStep(tc.ctx, af, tc.comp, tc.patcher, tc.cluster, tc.namespace, m)
		require.Equal(t, tc.keeps, isMarked(m), name)
	}
}
