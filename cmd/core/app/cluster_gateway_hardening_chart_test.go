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

package app

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
)

func clusterGatewayPodSpec(t *testing.T, values map[string]interface{}) corev1.PodSpec {
	t.Helper()
	d := &appsv1.Deployment{}
	obj := clusterGatewayDocument(t, renderClusterGatewayChart(t, values, nil), "Deployment")
	require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj, d))
	require.Len(t, d.Spec.Template.Spec.Containers, 1)
	return d.Spec.Template.Spec
}

func clusterGatewayValues(gateway map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{"multicluster": map[string]interface{}{"clusterGateway": gateway}}
}

func TestClusterGatewayRunsAsNonRoot(t *testing.T) {
	spec := clusterGatewayPodSpec(t, nil)
	require.Equal(t, &corev1.PodSecurityContext{
		RunAsNonRoot:   ptr.To(true),
		RunAsUser:      ptr.To(int64(65532)),
		RunAsGroup:     ptr.To(int64(65532)),
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}, spec.SecurityContext)
	require.Equal(t, &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptr.To(false),
		ReadOnlyRootFilesystem:   ptr.To(true),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}, spec.Containers[0].SecurityContext)
}

func TestClusterGatewaySecurityContextOverrides(t *testing.T) {
	values := clusterGatewayValues(map[string]interface{}{
		"podSecurityContext": map[string]interface{}{"runAsUser": nil, "runAsGroup": int64(7)},
	})
	values["podSecurityContext"] = map[string]interface{}{"runAsGroup": int64(8), "fsGroup": int64(9)}
	values["securityContext"] = map[string]interface{}{"readOnlyRootFilesystem": false, "privileged": false}

	spec := clusterGatewayPodSpec(t, values)
	require.Nil(t, spec.SecurityContext.RunAsUser, "null removes the default, and there is no chart-wide value")
	require.Equal(t, ptr.To(int64(7)), spec.SecurityContext.RunAsGroup, "the gateway's own value wins")
	require.Equal(t, ptr.To(int64(9)), spec.SecurityContext.FSGroup, "the chart-wide value fills in")
	require.Equal(t, ptr.To(true), spec.Containers[0].SecurityContext.ReadOnlyRootFilesystem)
	require.Equal(t, ptr.To(false), spec.Containers[0].SecurityContext.Privileged)
}

// helm upgrade --reuse-values keeps the values of a release that had none of these keys.
func TestClusterGatewayRendersWithReusedValues(t *testing.T) {
	values := clusterGatewayValues(map[string]interface{}{
		"podSecurityContext": nil, "securityContext": nil,
	})
	spec := clusterGatewayPodSpec(t, values)
	require.Equal(t, &corev1.PodSecurityContext{}, spec.SecurityContext)
	require.Equal(t, &corev1.SecurityContext{}, spec.Containers[0].SecurityContext)
}

// Without secure TLS the gateway writes a self-signed certificate, which a read-only root
// filesystem refuses anywhere but on a volume.
func TestClusterGatewaySelfSignedCertOnVolume(t *testing.T) {
	const dir = "/var/run/cluster-gateway"
	certDir := "--cert-dir=" + dir

	spec := clusterGatewayPodSpec(t, clusterGatewayValues(map[string]interface{}{
		"secureTLS": map[string]interface{}{"enabled": false},
	}))
	require.Contains(t, spec.Containers[0].Args, certDir)
	mount := slices.IndexFunc(spec.Containers[0].VolumeMounts, func(m corev1.VolumeMount) bool { return m.MountPath == dir })
	require.GreaterOrEqual(t, mount, 0)
	name := spec.Containers[0].VolumeMounts[mount].Name
	volume := slices.IndexFunc(spec.Volumes, func(v corev1.Volume) bool { return v.Name == name })
	require.GreaterOrEqual(t, volume, 0)
	require.NotNil(t, spec.Volumes[volume].EmptyDir)

	require.NotContains(t, clusterGatewayPodSpec(t, nil).Containers[0].Args, certDir)
}
