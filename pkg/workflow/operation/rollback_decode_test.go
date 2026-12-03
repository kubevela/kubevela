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

package operation

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apicommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// The published-version rollback refuses a selected revision whose compressed spec cannot be
// decoded: read as is it has no components, and rolling back to it would empty the Application.
func TestPublishedRollbackRefusesAnUndecodableRevision(t *testing.T) {
	spec := v1beta1.ApplicationSpec{Components: []apicommon.ApplicationComponent{{Name: "web", Type: "webservice"}}}
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "myapp", Namespace: "default", Annotations: map[string]string{oam.AnnotationPublishVersion: "v2"}},
		Spec:       spec,
	}
	app.Status.Workflow = &apicommon.WorkflowStatus{Finished: true}
	bad := &v1beta1.ApplicationRevision{}
	require.NoError(t, json.Unmarshal([]byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"ApplicationRevision",`+
		`"metadata":{"name":"myapp-v1","namespace":"default","labels":{"app.oam.dev/name":"myapp"},"annotations":{"app.oam.dev/publishVersion":"v1"}},`+
		`"spec":{"compression":{"type":"gzip","data":"eHh4"}},"status":{"succeeded":true}}`), bad))
	require.Error(t, bad.Spec.DecodeError())
	// The tracker of the revision rolled back to, so the rollback gets as far as the spec.
	rt := &v1beta1.ResourceTracker{ObjectMeta: metav1.ObjectMeta{Name: "myapp-v1-default", Labels: map[string]string{
		oam.LabelAppName: "myapp", oam.LabelAppNamespace: "default", oam.LabelAppRevision: "myapp-v1"}},
		Spec: v1beta1.ResourceTrackerSpec{Type: v1beta1.ResourceTrackerTypeVersioned, ApplicationGeneration: 1}}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(app, bad, rt).WithStatusSubresource(&v1beta1.Application{}).Build()

	err := NewApplicationWorkflowOperator(cli, nil, app.DeepCopy()).Rollback(context.Background())
	require.ErrorContains(t, err, "cannot be used")

	got := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(app), got))
	require.Equal(t, spec, got.Spec, "the Application is left as it was")
	require.Empty(t, oam.GetControllerRequirement(got), "the Application is not frozen")
}
