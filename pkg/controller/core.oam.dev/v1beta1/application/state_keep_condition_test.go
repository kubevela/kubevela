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

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	monitorContext "github.com/kubevela/pkg/monitor/context"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

type stateKeeperStub struct {
	resourcekeeper.ResourceKeeper
	err error
}

func (s *stateKeeperStub) StateKeep(context.Context) error { return s.err }

// The condition follows the latest repair, and appears only once one has failed.
func TestStateKeepConditionFollowsTheLatestRepair(t *testing.T) {
	r := &Reconciler{Recorder: event.NewNopRecorder()}
	app := &v1beta1.Application{}
	keeper := &stateKeeperStub{}
	handler := &AppHandler{app: app, resourceKeeper: keeper}
	run := func(err error) {
		keeper.err = err
		r.stateKeep(monitorContext.NewTraceContext(context.Background(), ""), handler, app)
	}

	run(nil)
	require.Empty(t, app.Status.Conditions, "an app whose repairs never failed gains no condition")

	run(errors.New("quota exceeded"))
	got := app.Status.GetCondition(stateKeepCondition)
	require.Equal(t, corev1.ConditionFalse, got.Status)
	require.Contains(t, got.Message, "quota exceeded")

	run(nil)
	got = app.Status.GetCondition(stateKeepCondition)
	require.Equal(t, corev1.ConditionTrue, got.Status)
	require.Empty(t, got.Message)
	require.Len(t, app.Status.Conditions, 1)
}
