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

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
)

func TestRecordRedirectedTypes(t *testing.T) {
	rec := &recordingRecorder{}
	r := &Reconciler{Recorder: rec}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "redirected-app", Namespace: "team-a"}}
	af := &appfile.Appfile{ParsedComponents: []*appfile.Component{
		{Name: "web", Reference: "kserve-inference", FullTemplate: &appfile.Template{ReplacedBy: "kserve/v1/inference"},
			Traits: []*appfile.Trait{{Reference: "x", FullTemplate: &appfile.Template{ReplacedBy: "y"}}}},
	}}
	r.recordRedirectedTypes(app, af.ReplacedTypes())

	require.Len(t, rec.events, 2)
	require.Equal(t, event.TypeNormal, rec.events[0].Type)
	require.Equal(t, event.Reason(velatypes.ReasonTypeRedirected), rec.events[0].Reason)
	require.Equal(t, `type "kserve-inference" is redirected to "kserve/v1/inference"`, rec.events[0].Message)
	require.Equal(t, `type "x" is redirected to "y"`, rec.events[1].Message)

	cond := app.Status.GetCondition(redirectedCondition)
	require.Equal(t, corev1.ConditionTrue, cond.Status)
	require.Equal(t, condition.ConditionReason(velatypes.ReasonTypeRedirected), cond.Reason)
	require.Equal(t, `component type "kserve-inference" is redirected to "kserve/v1/inference"; trait "x" is redirected to "y"`, cond.Message)

	r.recordRedirectedTypes(app, nil)
	for _, c := range app.Status.Conditions {
		require.NotEqual(t, redirectedCondition, c.Type, "an Application that stops naming old types loses the condition")
	}
}

// Redirected is informational: Ready goes by the phase and the components'
// health alone.
func TestReadyIgnoresRedirected(t *testing.T) {
	status := &common.AppStatus{Services: []common.ApplicationComponentStatus{{Name: "web", Healthy: true}}}
	status.SetConditions(condition.Condition{Type: redirectedCondition, Status: corev1.ConditionTrue,
		Reason: condition.ConditionReason(velatypes.ReasonTypeRedirected), Message: `component type "a" is redirected to "b"`})
	ready := readyCondition(status, common.ApplicationRunning)
	require.Equal(t, corev1.ConditionTrue, ready.Status)
	require.Equal(t, condition.ReasonReconcileSuccess, ready.Reason)

	syncReadyCondition(status, common.ApplicationRunning)
	require.Equal(t, corev1.ConditionTrue, status.GetCondition(condition.TypeReady).Status)

	status.Services[0].Healthy = false
	require.Equal(t, "web: not healthy", readyCondition(status, common.ApplicationRunning).Message)
}
