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

package sources

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// kubeListTemplate lists the ConfigMaps of a namespace with vela/kube.
const kubeListTemplate = `
import "vela/kube"
schema: {count: int}
$internal: {key: "kl", keyInputs: []}
parameter: {namespace: string}
_res: kube.#List & {$params: {resource: {apiVersion: "v1", kind: "ConfigMap"}, filter: namespace: parameter.namespace}}
output: count: len(_res.$returns.items)
`

// What a source reads with vela/kube is reserved against the render's budget before CUE parses
// it, as an HTTP response is: a list that does not fit fails the render with the budget error.
func TestKubeListIsReservedAgainstTheRendersBudget(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	withEvalGate(t)
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	var objs []client.Object
	for i := 0; i < 8; i++ {
		objs = append(objs, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("cm-%d", i), Namespace: "ns"},
			Data:       map[string]string{"v": strings.Repeat("v", 4<<10)},
		})
	}
	prev := singleton.KubeClient.Get()
	singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build())
	t.Cleanup(func() { singleton.KubeClient.Set(prev) })

	resolve := func() (map[string]interface{}, error) {
		// The Application lives in ns, so its source may list that namespace.
		pCtx := process.NewContext(process.ContextData{Namespace: "ns", CompName: "web", AppName: "app"})
		pCtx.SetCtx(renderscope.WithAppNamespace(pCtx.GetCtx(), "ns"))
		pCtx.PushData(process.ContextAppSources, map[string]map[string]interface{}{"cms": {"namespace": "ns"}})
		pCtx.PushData(process.ContextAppSourceTypes, map[string]string{"cms": "kl"})
		pCtx.PushData(process.ContextAppSourceTemplates, map[string]string{"kl": kubeListTemplate})
		return newTestResolver(pCtx).resolve("cms")
	}

	v, err := resolve()
	require.NoError(t, err)
	assert.EqualValues(t, 8, v["count"])

	// Eight 4 KiB values are about 32 KiB of JSON, reserved at 8 times that.
	withResolvedBytesBudget(t, 128<<10)
	forgetRefreshBackoffs()
	_, err = resolve()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read fewer or smaller sources")
}
