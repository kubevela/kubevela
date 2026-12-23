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
	"time"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
)

const (
	minPostDispatchWait     = 3 * time.Second
	maxPostDispatchWait     = 60 * time.Second
	postDispatchWaitDivisor = 4
)

// postDispatchWait is how soon to check an Application again while a
// PostDispatch trait it has dispatched is not yet healthy, or 0 to leave it to
// the resync. Once the workflow has finished nothing else requeues the
// Application, and the controller does not watch what a trait dispatches, so
// without this a trait whose output becomes ready shortly after is reported
// unhealthy until the resync.
//
// The wait grows with the time since the workflow ended, as the garbage
// collection backoff does, and stops once a resync has passed: a trait still
// unhealthy by then is left to the resync like any other. resync is the
// Application's own interval, so the last wait ends at that point.
func postDispatchWait(services []common.ApplicationComponentStatus, postDispatch map[string]map[string]bool, workflowEnd, now time.Time, resync time.Duration) time.Duration {
	if workflowEnd.IsZero() || !postDispatchTraitWaiting(services, postDispatch) {
		return 0
	}
	elapsed := now.Sub(workflowEnd)
	if elapsed >= resync {
		return 0
	}
	wait := elapsed / postDispatchWaitDivisor
	if wait < minPostDispatchWait {
		wait = minPostDispatchWait
	}
	if wait > maxPostDispatchWait {
		wait = maxPostDispatchWait
	}
	if remaining := resync - elapsed; wait > remaining {
		wait = remaining
	}
	return wait
}

// postDispatchTraitWaiting reports a PostDispatch trait that has been
// dispatched, its component's workload being healthy, and is not healthy. A
// trait on an unhealthy workload is pending and is not dispatched yet.
func postDispatchTraitWaiting(services []common.ApplicationComponentStatus, postDispatch map[string]map[string]bool) bool {
	for _, svc := range services {
		traits := postDispatch[svc.Name]
		if len(traits) == 0 || !(svc.WorkloadHealthy || svc.Healthy) {
			continue
		}
		for _, ts := range svc.Traits {
			if traits[ts.Type] && !ts.Healthy && !ts.Pending {
				return true
			}
		}
	}
	return false
}

// postDispatchTraitTypes returns, by component name, the types of the
// component's PostDispatch traits.
func postDispatchTraitTypes(af *appfile.Appfile) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, comp := range af.ParsedComponents {
		for _, tr := range comp.Traits {
			if tr.FullTemplate == nil || tr.FullTemplate.TraitDefinition == nil ||
				tr.FullTemplate.TraitDefinition.Spec.Stage != v1beta1.PostDispatch {
				continue
			}
			if out[comp.Name] == nil {
				out[comp.Name] = map[string]bool{}
			}
			out[comp.Name][tr.Name] = true
		}
	}
	return out
}
