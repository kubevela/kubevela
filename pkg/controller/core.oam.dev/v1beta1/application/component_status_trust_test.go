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

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/componentdispatch"
	"github.com/oam-dev/kubevela/pkg/multicluster"
)

// On a cluster joined --dispatch-only, the hub believes only a status that cluster's vela-agent
// signed; on any other cluster, the status as it stands.
func TestTrustsOnlyAStatusTheClustersAgentSigned(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	agents := fake.NewClientBuilder().WithScheme(scheme).Build()
	key, err := componentdispatch.EnsureAgentKey(ctx, agents, "vela-system")
	require.NoError(t, err)
	cm := &corev1.ConfigMap{}
	require.NoError(t, agents.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: componentdispatch.AgentKeyConfigMap}, cm))
	recorded, err := componentdispatch.FormatAgentKey(cm.Data)
	require.NoError(t, err)

	credential := func(name string, dispatchOnly bool) *corev1.Secret {
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: multicluster.ClusterGatewaySecretNamespace}}
		if dispatchOnly {
			s.Labels = map[string]string{multicluster.LabelDispatchOnly: "true"}
			s.Annotations = map[string]string{multicluster.AnnotationAgentStatusKey: recorded}
		}
		return s
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(credential("narrow", true), credential("broad", false)).Build()
	recorder := record.NewFakeRecorder(10)
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "default"}}
	h := &AppHandler{Client: cli, app: app, recorder: event.NewAPIRecorder(recorder)}

	report := func(signed bool) *v1alpha1.Component {
		c := &v1alpha1.Component{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: "uid-1"},
			Spec:   v1alpha1.ComponentSpec{Revision: 2},
			Status: v1alpha1.ComponentStatus{ObservedRevision: 2, Health: &common.ApplicationComponentStatus{Name: "web", Healthy: true}}}
		if signed {
			require.NoError(t, componentdispatch.SignStatus(key, c))
		}
		return c
	}

	signed := report(true)
	h.trustStatus(ctx, "narrow", signed)
	require.Equal(t, int64(2), signed.Status.ObservedRevision, "a status its vela-agent signed stands")

	forged := report(true)
	forged.Status.Health.Healthy = false
	h.trustStatus(ctx, "narrow", forged)
	require.Equal(t, v1alpha1.ComponentStatus{}, forged.Status, "a status changed since is ignored: not yet applied")
	require.Contains(t, <-recorder.Events, "UnverifiedComponentStatus")

	unsigned := report(false)
	h.trustStatus(ctx, "narrow", unsigned)
	require.Equal(t, v1alpha1.ComponentStatus{}, unsigned.Status, "an unsigned status is ignored")

	for _, cluster := range []string{"broad", multicluster.ClusterLocalName, ""} {
		other := report(false)
		h.trustStatus(ctx, cluster, other)
		require.Equal(t, int64(2), other.Status.ObservedRevision, "cluster %q was not joined --dispatch-only", cluster)
	}
}
