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

// Package resourcehealth reads the health of one object in an Application's
// resource tree, for the kinds the tree has no rules of its own for.
package resourcehealth

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kstatus "sigs.k8s.io/cli-utils/pkg/kstatus/status"

	"github.com/oam-dev/kubevela/pkg/utils/types"
)

// SourceKStatus is the Source of a health kstatus read.
const SourceKStatus = "kstatus"

// KStatus is an object's health read by kstatus: Current is healthy, InProgress
// or Terminating is progressing, Failed is unhealthy, and anything else is
// unknown. The reason is kstatus's status; an object kstatus cannot read is
// unknown with the error as its message.
func KStatus(obj *unstructured.Unstructured) *types.HealthStatus {
	res, err := kstatus.Compute(obj)
	if err != nil {
		return &types.HealthStatus{Status: types.HealthStatusUnKnown, Reason: string(kstatus.UnknownStatus), Message: err.Error(), Source: SourceKStatus}
	}
	code := types.HealthStatusUnKnown
	switch res.Status {
	case kstatus.CurrentStatus:
		code = types.HealthStatusHealthy
	case kstatus.InProgressStatus, kstatus.TerminatingStatus:
		code = types.HealthStatusProgressing
	case kstatus.FailedStatus:
		code = types.HealthStatusUnHealthy
	default:
	}
	return &types.HealthStatus{Status: code, Reason: string(res.Status), Message: res.Message, Source: SourceKStatus}
}
