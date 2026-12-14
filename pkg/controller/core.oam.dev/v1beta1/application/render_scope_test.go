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

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// A component is rendered outside the workflow too: the source refresh and the health check
// call apply and health-check with the reconcile's own context. Those renders must carry the
// Application's render scope as the workflow's do, or every confined read in them (a source's
// kube.#Get) is refused for recording no Application namespace.
func TestRendersOutsideTheWorkflowCarryTheApplicationsScope(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}}
	h := &AppHandler{Client: fake.NewClientBuilder().WithScheme(common.Scheme).Build(), app: app}
	af := &appfile.Appfile{Name: "shop", Namespace: "team-a"}

	s, ok := renderscope.From(h.withRenderScope(context.Background(), af))
	require.True(t, ok)
	require.Equal(t, "team-a", s.AppNamespace)

	recorded := renderscope.WithAppNamespace(context.Background(), "team-a")
	recorded = renderscope.WithPlacements(recorded, map[string][]string{"spoke-1": {"service-x"}})
	s, _ = renderscope.From(h.withRenderScope(recorded, af))
	require.Equal(t, map[string][]string{"spoke-1": {"service-x"}}, s.Placements, "a scope already recorded (a deploy step's) is kept")
}
