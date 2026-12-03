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

package componentdefinition

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// servingXBucket serves the kind the definitions below name.
func servingXBucket() meta.RESTMapper {
	gv := schema.GroupVersion{Group: "example.io", Version: "v1"}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{gv})
	mapper.Add(gv.WithKind("XBucket"), meta.RESTScopeNamespace)
	return mapper
}

// An addon's definition can name a kind its own chart installs: it is
// pending until the addon's workflow has run, and its workload is checked
// when it becomes available instead.
func TestAPendingAddonDefinitionMayNameAKindNotYetServed(t *testing.T) {
	cd := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "xbucket", Namespace: "vela-system"},
		Spec: v1beta1.ComponentDefinitionSpec{Workload: common.WorkloadTypeDescriptor{
			Type:       "xbuckets.example.io",
			Definition: common.WorkloadGVK{APIVersion: "example.io/v1", Kind: "XBucket"},
		}},
	}
	mapper := servingXBucket()
	cd.Spec.Workload.Type = "other.example.io"
	require.Error(t, ValidateWorkload(mapper, cd), "an available definition's type must name its served kind")

	cd.Labels = map[string]string{oam.LabelAddonPending: "addon-crossplane"}
	require.NoError(t, ValidateWorkload(mapper, cd), "pending skips the check; the kind is checked when it becomes available")
}

// An addon installed by the addon component carries its definitions in its
// own Application, whose workflow applies them alongside the chart that
// serves their kinds.
func TestADefinitionAnAddonWorkflowAppliesMayNameAKindNotYetServed(t *testing.T) {
	cd := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "xbucket", Namespace: "vela-system", Labels: map[string]string{
			oam.LabelAppName: "addon-crossplane", oam.LabelAppNamespace: "vela-system",
		}},
		Spec: v1beta1.ComponentDefinitionSpec{Workload: common.WorkloadTypeDescriptor{
			Type:       "xbuckets.example.io",
			Definition: common.WorkloadGVK{APIVersion: "example.io/v1", Kind: "XBucket"},
		}},
	}
	mapper := servingXBucket()
	cd.Spec.Workload.Type = "other.example.io"
	require.NoError(t, ValidateWorkload(mapper, cd))

	cd.Labels[oam.LabelAppNamespace] = "team-a"
	require.Error(t, ValidateWorkload(mapper, cd), "an addon's Application lives in the system namespace")
	cd.Labels[oam.LabelAppNamespace] = "vela-system"
	cd.Labels[oam.LabelAppName] = "shop"
	require.Error(t, ValidateWorkload(mapper, cd), "only an addon's Application")
}
