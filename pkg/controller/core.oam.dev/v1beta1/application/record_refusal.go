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
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
)

// resourcesRecordedCondition is False once a record of the current workflow run was refused at
// the tracker decode ceiling: the resources refused were never recorded, though older
// generations may hold them, so the garbage collection of the failed run collects no older
// generation (resourcekeeper.WithRecordRefused). The keeper notes the refusal on the current
// tracker as well, but with a patch of its own that can fail; the condition is written with the
// workflow's status, so a reconcile that reads the run as failed reads the condition too. It is
// not kept when the workflow restarts (only the known types up to rendering are): it belongs to
// the run.
const resourcesRecordedCondition = "ResourcesRecorded"

// reasonRecordRefused is the reason of a False resourcesRecordedCondition.
const reasonRecordRefused condition.ConditionReason = "RecordRefused"

// keepRecordRefusal keeps a refusal at the tracker decode ceiling among the errors of a
// dispatch, for reportRecordRefusal, and returns err. Dispatches run from parallel workflow
// steps, so the refusal is stored atomically and only reported on the reconcile's goroutine.
func (h *AppHandler) keepRecordRefusal(err error) error {
	var refusal *resourcetracker.RecordRefusedError
	if errors.As(err, &refusal) {
		h.recordRefusal.Store(refusal)
	}
	return err
}

// reportRecordRefusal sets resourcesRecordedCondition on status when a dispatch of this
// reconcile was refused at the tracker decode ceiling. It runs once the workflow's steps have
// returned, before the status is written.
func (h *AppHandler) reportRecordRefusal(status *common.AppStatus) {
	refusal := h.recordRefusal.Load()
	if refusal == nil {
		return
	}
	status.SetConditions(condition.Condition{
		Type:               resourcesRecordedCondition,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.NewTime(time.Now()),
		Reason:             reasonRecordRefused,
		Message:            refusal.Error(),
	})
}

// recordRefusedIn reports whether status records a refused record of the current run
// (resourcesRecordedCondition).
func recordRefusedIn(status *common.AppStatus) bool {
	return status.GetCondition(resourcesRecordedCondition).Status == corev1.ConditionFalse
}
