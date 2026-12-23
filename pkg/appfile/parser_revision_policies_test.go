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
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// An Application pinned to a revision is parsed from it on every reconcile, and
// a built-in policy has no PolicyDefinition there to be found.
func TestParsePoliciesFromRevisionAcceptsBuiltinTypes(t *testing.T) {
	p := &Parser{client: fake.NewClientBuilder().WithScheme(common2.Scheme).Build()}
	for _, policyType := range []string{
		v1alpha1.GarbageCollectPolicyType,
		v1alpha1.ApplyOncePolicyType,
		v1alpha1.SharedResourcePolicyType,
		v1alpha1.TakeOverPolicyType,
		v1alpha1.ReadOnlyPolicyType,
		v1alpha1.ResourceUpdatePolicyType,
		v1alpha1.EnvBindingPolicyType,
		v1alpha1.TopologyPolicyType,
		v1alpha1.ReplicationPolicyType,
		v1alpha1.DebugPolicyType,
		v1alpha1.OverridePolicyType,
	} {
		t.Run(policyType, func(t *testing.T) {
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "ns"},
				Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{
					Name: "p", Type: policyType, Properties: &runtime.RawExtension{Raw: []byte(`{}`)},
				}}},
			}
			af := &Appfile{Name: "a", Namespace: "ns", app: app, AppRevision: &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "a-v1"}}}
			require.NoError(t, p.parsePoliciesFromRevision(context.Background(), af))
			require.Empty(t, af.ParsedPolicies, "a built-in policy renders nothing")
		})
	}
}
