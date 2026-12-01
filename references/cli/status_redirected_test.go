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

package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	commonutil "github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

func TestStatusShowsARedirectedType(t *testing.T) {
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
			{Name: "web", Type: "kserve-inference", Traits: []common.ApplicationTrait{{Type: "x"}, {Type: "labels"}}},
			{Name: "db", Type: "postgres"},
		}},
		Status: common.AppStatus{Services: []common.ApplicationComponentStatus{
			{Name: "web", Healthy: true, Traits: []common.ApplicationTraitStatus{{Type: "x", Healthy: true}, {Type: "labels", Healthy: true}}},
			{Name: "db", Healthy: true},
		}},
	}
	app.Status.SetConditions(condition.Condition{Type: "Redirected", Status: corev1.ConditionTrue,
		Reason:  condition.ConditionReason(velatypes.ReasonTypeRedirected),
		Message: `component type "kserve-inference" is redirected to "kserve/v1/inference"; trait "x" is redirected to "y" (not permitted)`})
	cli := fake.NewClientBuilder().WithScheme(commonutil.Scheme).WithObjects(app).Build()

	out := &bytes.Buffer{}
	require.NoError(t, loopCheckStatus(cli, cmdutil.IOStreams{Out: out, ErrOut: out}, "shop", "team-a"))
	require.Contains(t, out.String(), "    Type: kserve-inference (redirected to kserve/v1/inference)\n")
	require.Contains(t, out.String(), "      Type: x (redirected to y, not permitted)\n")
	require.Contains(t, out.String(), "      Type: labels\n")
	require.Contains(t, out.String(), "    Type: postgres\n")
}
