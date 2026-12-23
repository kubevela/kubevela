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
	"errors"
	"testing"

	monitorContext "github.com/kubevela/pkg/monitor/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// refusingKeeper dispatches nothing and returns err.
type refusingKeeper struct {
	resourcekeeper.ResourceKeeper
	err error
}

func (k refusingKeeper) Dispatch(context.Context, []*unstructured.Unstructured, []apply.ApplyOption, ...resourcekeeper.DispatchOption) error {
	return k.err
}

// An object the API server refuses is recorded on the PostDispatch trait that
// rendered it, and its component is unhealthy.
func TestApplyPostDispatchTraitsRecordsRefusedDispatch(t *testing.T) {
	schematic := func(template string) *common.Schematic {
		return &common.Schematic{CUE: &common.CUE{Template: template}}
	}
	comp := common.ApplicationComponent{Name: "cm", Type: "worker",
		Traits: []common.ApplicationTrait{{Type: "post-svc", Properties: &runtime.RawExtension{Raw: []byte(`{}`)}}}}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "ns"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{comp}}}
	rev := &v1beta1.ApplicationRevision{Spec: v1beta1.ApplicationRevisionSpec{ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
		ComponentDefinitions: map[string]*v1beta1.ComponentDefinition{"worker": {
			ObjectMeta: metav1.ObjectMeta{Name: "worker"},
			Spec: v1beta1.ComponentDefinitionSpec{
				Workload:  common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "v1", Kind: "ConfigMap"}},
				Schematic: schematic(`output: {apiVersion: "v1", kind: "ConfigMap"}` + "\nparameter: {}"),
			},
		}},
		TraitDefinitions: map[string]*v1beta1.TraitDefinition{"post-svc": {
			ObjectMeta: metav1.ObjectMeta{Name: "post-svc"},
			Spec: v1beta1.TraitDefinitionSpec{Stage: v1beta1.PostDispatch,
				Schematic: schematic(`outputs: svc: {apiVersion: "v1", kind: "Service", metadata: name: "Not_Valid"}` + "\nparameter: {}")},
		}},
	}}}
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).Build()
	for name, svc := range map[string]common.ApplicationComponentStatus{
		"workload health recorded": {Name: "cm", Namespace: "ns", Healthy: true, WorkloadHealthy: true},
		// As with a component whose workload a manageWorkload trait renders.
		"only component health recorded": {Name: "cm", Namespace: "ns", Healthy: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := &AppHandler{Client: cli, app: app, currentAppRev: rev,
				resourceKeeper: refusingKeeper{err: errors.New(`Service "Not_Valid" is invalid`)},
				services:       []common.ApplicationComponentStatus{svc},
			}

			// The second pass is the next reconcile, which has to try again.
			for range 2 {
				err := h.applyPostDispatchTraits(monitorContext.NewTraceContext(context.Background(), "test"), appfile.NewApplicationParser(cli), &appfile.Appfile{Name: "app", Namespace: "ns"})
				require.ErrorContains(t, err, "failed to dispatch PostDispatch traits for component cm")

				require.Len(t, h.services, 1)
				got := h.services[0]
				assert.False(t, got.Healthy, "the component is unhealthy")
				assert.True(t, got.WorkloadHealthy, "the workload itself is untouched, so the next reconcile tries again")
				require.Len(t, got.Traits, 1)
				assert.Equal(t, "post-svc", got.Traits[0].Type)
				assert.False(t, got.Traits[0].Healthy)
				assert.Contains(t, got.Traits[0].Message, `Service "Not_Valid" is invalid`)
			}
		})
	}
}

// A PostDispatch trait that fails to render is listed as unhealthy with the
// error, and its component is unhealthy.
func TestWithFailedPostDispatchTraits(t *testing.T) {
	const msg = "failed to generate manifest for PostDispatch traits of component cm: parameter.count: invalid value 9"
	traitByType := func(svc common.ApplicationComponentStatus, typ string) []common.ApplicationTraitStatus {
		var out []common.ApplicationTraitStatus
		for _, ts := range svc.Traits {
			if ts.Type == typ {
				out = append(out, ts)
			}
		}
		return out
	}

	t.Run("a trait with no status gets an unhealthy entry", func(t *testing.T) {
		svc := common.ApplicationComponentStatus{Name: "cm", Healthy: true, WorkloadHealthy: true}
		got := withFailedPostDispatchTraits(svc, []*appfile.Trait{{Name: "post-label"}}, msg)

		assert.False(t, got.Healthy, "the component is unhealthy")
		assert.True(t, got.WorkloadHealthy, "the workload itself is untouched")
		entries := traitByType(got, "post-label")
		if assert.Len(t, entries, 1) {
			assert.False(t, entries[0].Healthy)
			assert.False(t, entries[0].Pending)
			assert.Equal(t, msg, entries[0].Message)
		}
	})

	t.Run("a pending entry for the trait is replaced", func(t *testing.T) {
		svc := common.ApplicationComponentStatus{Name: "cm", Healthy: true, Traits: []common.ApplicationTraitStatus{
			{Type: "post-label", Pending: true, Message: "waiting"},
		}}
		entries := traitByType(withFailedPostDispatchTraits(svc, []*appfile.Trait{{Name: "post-label"}}, msg), "post-label")
		if assert.Len(t, entries, 1) {
			assert.False(t, entries[0].Pending)
			assert.Equal(t, msg, entries[0].Message)
		}
	})

	t.Run("other traits keep their status", func(t *testing.T) {
		scaler := common.ApplicationTraitStatus{Type: "scaler", Healthy: true, Message: "ok"}
		svc := common.ApplicationComponentStatus{Name: "cm", Healthy: true, Traits: []common.ApplicationTraitStatus{scaler}}
		got := withFailedPostDispatchTraits(svc, []*appfile.Trait{{Name: "post-label"}}, msg)
		assert.Equal(t, []common.ApplicationTraitStatus{scaler}, traitByType(got, "scaler"))
	})

	t.Run("the input is not modified", func(t *testing.T) {
		svc := common.ApplicationComponentStatus{Name: "cm", Healthy: true, Traits: []common.ApplicationTraitStatus{
			{Type: "post-label", Pending: true},
		}}
		_ = withFailedPostDispatchTraits(svc, []*appfile.Trait{{Name: "post-label"}}, msg)
		assert.True(t, svc.Healthy)
		assert.True(t, svc.Traits[0].Pending)
	})
}
