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
	"context"
	"os"
	"strings"
	"testing"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// The parameter checks admission runs under EnableCueValidation compile the
// template too, so they record the definition's tier as the render does: the
// shipped helmchart (vela-system) may create its release namespace, a copy
// installed in the Application's namespace may not.
func TestCueValidationRecordsTheDefinitionTier(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCueValidation, true)
	raw, err := os.ReadFile("../../charts/vela-core/definitions/helmchart.yaml")
	require.NoError(t, err)
	src := strings.ReplaceAll(string(raw), `'{{ include "systemDefinitionNamespace" . }}'`, "vela-system")
	src = strings.ReplaceAll(src, `#{{ include "definitionRestrictions" (dict "name" "helmchart" "kind" "ComponentDefinition" "root" $) }}`, "")

	for _, tc := range []struct {
		installedIn string
		refused     bool
	}{{"vela-system", false}, {"team", true}} {
		t.Run(tc.installedIn, func(t *testing.T) {
			cd := &v1beta1.ComponentDefinition{}
			require.NoError(t, yaml.Unmarshal([]byte(src), cd))
			cd.Namespace = tc.installedIn
			sch := runtime.NewScheme()
			require.NoError(t, v1beta1.AddToScheme(sch))
			require.NoError(t, corev1.AddToScheme(sch))
			cli := fake.NewClientBuilder().WithScheme(sch).WithObjects(cd).Build()
			prev := singleton.KubeClient.Get()
			singleton.KubeClient.Set(cli)
			t.Cleanup(func() { singleton.KubeClient.Set(prev) })
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "team"},
				Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
					Name: "p", Type: "helmchart",
					Properties: util.Object2RawExtension(map[string]any{
						// nothing listens here, so a render that gets past the
						// release check fails on the fetch
						"chart":   map[string]any{"source": "oci://127.0.0.1:1/x", "version": "1.0.0"},
						"release": map[string]any{"name": "r", "namespace": "team"},
						"options": map[string]any{"createNamespace": true},
					}),
				}}},
			}
			ctx := util.SetNamespaceInCtx(context.Background(), app.Namespace)
			p := NewApplicationParser(cli)
			af, err := p.GenerateAppFile(ctx, app)
			require.NoError(t, err)
			err = p.ValidateCUESchematicAppfile(ctx, af)
			require.Error(t, err)
			if tc.refused {
				require.Contains(t, err.Error(), "may not create its namespace")
			} else {
				require.NotContains(t, err.Error(), "may not create its namespace")
			}
		})
	}
}
