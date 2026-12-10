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
	"fmt"
	"testing"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
)

// A dispatch refused at the tracker decode ceiling, however the error was wrapped on its way
// up (with the failure to note it on the tracker among them), is reported on the status as
// ResourcesRecorded=False, which the failed-run garbage collection reads in the reconciles
// after it; the condition belongs to the run, so a restarted workflow drops it.
func TestRecordRefusalIsKeptWithTheRunStatus(t *testing.T) {
	h := &AppHandler{}
	status := &common.AppStatus{}
	require.Error(t, h.keepRecordRefusal(errors.New("an apply failed")))
	h.reportRecordRefusal(status)
	require.False(t, recordRefusedIn(status), "an error that is no refusal")
	require.Empty(t, status.Conditions)

	refusal := &resourcetracker.RecordRefusedError{Tracker: "app-v2-default", Size: 2 << 20, Limit: 1 << 20}
	noted := fmt.Errorf("%w (and the refusal could not be noted on the current resourcetracker: %w)", refusal, errors.New("patch failed"))
	err := errors.Wrapf(noted, "failed to record resources in resourcetracker %s", "app-v2-default")
	require.Equal(t, err, h.keepRecordRefusal(err), "the error is returned as it came")
	h.keepRecordRefusal(errors.New("a later step failed otherwise"))
	h.reportRecordRefusal(status)
	require.True(t, recordRefusedIn(status))
	cond := status.GetCondition(resourcesRecordedCondition)
	require.Equal(t, corev1.ConditionFalse, cond.Status)
	require.Equal(t, reasonRecordRefused, cond.Reason)
	require.Equal(t, refusal.Error(), cond.Message)
	// A restarted workflow keeps only the conditions of the known types up to rendering.
	_, err = common.ParseApplicationConditionType(string(cond.Type))
	require.Error(t, err, "the condition outlived its run")

	// A later reconcile reads it from the stored status, with a handler that kept nothing.
	(&AppHandler{}).reportRecordRefusal(status)
	require.True(t, recordRefusedIn(status))
}
