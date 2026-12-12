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

package appfile

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/legacy"
)

// A component template that reads the cluster renders only while vela-core
// runs with --legacy-workload-read-providers (audit by default on this
// release line), and its reads stay confined.
func TestWorkloadReadProvidersNeedTheLegacyFlag(t *testing.T) {
	reader := func(ns string) string {
		return `import "vela/kube"
_r: kube.#Get & {$params: resource: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "settings", namespace: "` + ns + `"}}}
output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "copy", data: v: _r.$returns.data.v}`
	}
	settings := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "team-a"}, Data: map[string]string{"v": "mine"}}
	platformSettings := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "vela-system"}, Data: map[string]string{"v": "platform"}}

	prev := velacuex.LegacyWorkloadReadProviders
	t.Cleanup(func() { velacuex.LegacyWorkloadReadProviders = prev })
	require.Equal(t, legacy.Audit, prev, "this release line keeps reads working by default, and reports them")

	velacuex.LegacyWorkloadReadProviders = legacy.Off
	err := renderIn(t, "c", nil, tenantCompDef("c", "vela-system", reader("team-a")), settings)
	require.ErrorContains(t, err, "kube.#Get is not available in component, trait or policy templates")
	require.ErrorContains(t, err, "--legacy-workload-read-providers=audit or on")

	velacuex.LegacyWorkloadReadProviders = legacy.Audit
	require.NoError(t, renderIn(t, "c", nil, tenantCompDef("c", "vela-system", reader("team-a")), settings))
	require.ErrorContains(t, renderIn(t, "c", nil, tenantCompDef("c", "vela-system", reader("vela-system")), platformSettings),
		"readable-from", "the flag does not lift the read rule")
}
