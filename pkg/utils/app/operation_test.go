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

package app_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	apputil "github.com/oam-dev/kubevela/pkg/utils/app"
	utilcommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

// Read as is, a revision whose compressed spec could not be decoded has no
// components; rolling back to it would empty the Application and delete
// everything it runs, so the rollback is refused and nothing changes.
func TestRollbackRefusesAnUndecodedRevision(t *testing.T) {
	ctx := context.Background()
	spec := v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
		Name: "web", Type: "webservice", Properties: &runtime.RawExtension{Raw: []byte(`{"image":"a"}`)},
	}}}
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "myapp", Namespace: "default"},
		Spec:       spec,
		Status:     common.AppStatus{LatestRevision: &common.Revision{Name: "myapp-v1", Revision: 1}},
	}
	good := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "myapp-v1", Namespace: "default",
		Labels: map[string]string{oam.LabelAppName: "myapp", oam.LabelAppNamespace: "default"}}}
	good.Spec.Application.Spec = spec
	bad := &v1beta1.ApplicationRevision{}
	require.NoError(t, json.Unmarshal([]byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"ApplicationRevision","metadata":{"name":"myapp-v2","namespace":"default","labels":{"app.oam.dev/name":"myapp","app.oam.dev/namespace":"default"}},"spec":{"compression":{"type":"gzip","data":"eHh4"}}}`), bad))
	require.Error(t, bad.Spec.DecodeError())
	cli := fake.NewClientBuilder().WithScheme(utilcommon.Scheme).WithObjects(app, good, bad).WithStatusSubresource(&v1beta1.Application{}).Build()

	_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", "default", "myapp-v2", "rollback-1")
	require.ErrorContains(t, err, "compressed spec of this ApplicationRevision cannot be used")

	got := &v1beta1.Application{}
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "default", Name: "myapp"}, got))
	require.Equal(t, spec, got.Spec, "the Application is left as it was")
	// The rollback would name its revision after the latest (myapp-v2, the bad one's name), so
	// the whole list is checked: still the two revisions, the bad one still undecodable.
	revs := &v1beta1.ApplicationRevisionList{}
	require.NoError(t, cli.List(ctx, revs, client.InNamespace("default")))
	names := map[string]*v1beta1.ApplicationRevision{}
	for i := range revs.Items {
		names[revs.Items[i].Name] = &revs.Items[i]
	}
	require.Len(t, names, 2, "no revision is created")
	require.Contains(t, names, "myapp-v1")
	require.Contains(t, names, "myapp-v2")
	require.Error(t, names["myapp-v2"].Spec.DecodeError(), "the undecodable revision is left as it was")
}
