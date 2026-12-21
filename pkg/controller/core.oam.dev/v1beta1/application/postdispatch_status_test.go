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

	"github.com/stretchr/testify/assert"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/pkg/appfile"
)

// A PostDispatch trait that fails to render is listed as unhealthy with the
// error, and its component is unhealthy (kubevela/kubevela#8085).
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
