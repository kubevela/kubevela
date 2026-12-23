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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
)

func TestPostDispatchWait(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	const resync = 5 * time.Minute
	postDispatch := map[string]map[string]bool{"cm": {"post-job": true}}
	service := func(workloadHealthy bool, traits ...common.ApplicationTraitStatus) []common.ApplicationComponentStatus {
		return []common.ApplicationComponentStatus{{Name: "cm", WorkloadHealthy: workloadHealthy, Traits: traits}}
	}
	waiting := common.ApplicationTraitStatus{Type: "post-job", Message: "job not finished"}

	testCases := map[string]struct {
		services []common.ApplicationComponentStatus
		ended    time.Duration
		resync   time.Duration
		want     time.Duration
	}{
		"a trait just dispatched is checked at the base wait": {
			services: service(true, waiting), ended: 0, want: 3 * time.Second,
		},
		"the wait grows with the time since the workflow ended": {
			services: service(true, waiting), ended: 2 * time.Minute, want: 30 * time.Second,
		},
		"the wait is capped": {
			services: service(true, waiting), ended: 6 * time.Minute, resync: 10 * time.Minute, want: 60 * time.Second,
		},
		"the last wait ends at the resync": {
			services: service(true, waiting), ended: 4*time.Minute + 50*time.Second, want: 10 * time.Second,
		},
		"after a resync the trait is left to the resync": {
			services: service(true, waiting), ended: resync,
		},
		"a shorter per-application interval ends the checks sooner": {
			services: service(true, waiting), ended: 40 * time.Second, resync: 30 * time.Second,
		},
		"a healthy trait needs no early check": {
			services: service(true, common.ApplicationTraitStatus{Type: "post-job", Healthy: true}),
		},
		"a pending trait on a healthy workload is not dispatched yet": {
			services: service(true, common.ApplicationTraitStatus{Type: "post-job", Pending: true}),
		},
		"a component without a health policy counts as healthy": {
			services: []common.ApplicationComponentStatus{{Name: "cm", Healthy: true, Traits: []common.ApplicationTraitStatus{waiting}}},
			want:     3 * time.Second,
		},
		"an unhealthy workload keeps the resync": {
			services: service(false, waiting),
		},
		"an unhealthy default-stage trait is not this function's": {
			services: service(true, common.ApplicationTraitStatus{Type: "scaler"}),
		},
		"a component with no PostDispatch traits is skipped": {
			services: []common.ApplicationComponentStatus{{Name: "other", WorkloadHealthy: true, Traits: []common.ApplicationTraitStatus{waiting}}},
		},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			period := resync
			if tc.resync != 0 {
				period = tc.resync
			}
			assert.Equal(t, tc.want, postDispatchWait(tc.services, postDispatch, now.Add(-tc.ended), now, period))
		})
	}

	t.Run("no workflow end time means no early check", func(t *testing.T) {
		assert.Zero(t, postDispatchWait(service(true, waiting), postDispatch, time.Time{}, now, resync))
	})
}

func TestPostDispatchTraitTypes(t *testing.T) {
	trait := func(name string, stage v1beta1.StageType) *appfile.Trait {
		return &appfile.Trait{Name: name, FullTemplate: &appfile.Template{TraitDefinition: &v1beta1.TraitDefinition{
			Spec: v1beta1.TraitDefinitionSpec{Stage: stage},
		}}}
	}
	af := &appfile.Appfile{ParsedComponents: []*appfile.Component{
		{Name: "web", Traits: []*appfile.Trait{trait("post-job", v1beta1.PostDispatch), trait("scaler", v1beta1.DefaultDispatch), {Name: "no-template"}}},
		{Name: "plain", Traits: []*appfile.Trait{trait("scaler", v1beta1.DefaultDispatch)}},
	}}
	assert.Equal(t, map[string]map[string]bool{"web": {"post-job": true}}, postDispatchTraitTypes(af))
}
