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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func ownedBy(app *v1beta1.Application) []metav1.OwnerReference {
	return []metav1.OwnerReference{*metav1.NewControllerRef(app, v1beta1.SchemeGroupVersion.WithKind(v1beta1.ApplicationKind))}
}

// The status reference is tenant-writable (applications/status is not checked by admission),
// so only the engine-created context of the Application being reconciled is copied into its
// revision: in the Application's namespace, named for it, and controlled by its UID.
func TestRevisionStatusCopiesOnlyTheApplicationsOwnContext(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a", UID: "app-uid"}}
	other := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a", UID: "other-uid"}}
	cm := func(ns, name string, owners []metav1.OwnerReference) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, OwnerReferences: owners},
			Data: map[string]string{"vars": `{"from":"` + ns + "/" + name + `"}`}}
	}
	objects := []client.Object{
		cm("team-a", "workflow-shop-context", ownedBy(app)),
		cm("team-a", "workflow-shop-context-ab12x", ownedBy(app)),
		cm("vela-system", "workflow-shop-context", ownedBy(app)),
		cm("team-a", "platform-settings", ownedBy(app)),
		cm("team-a", "workflow-shop-context-zz9zz", nil),
		cm("team-a", "workflow-shop-context-qq1qq", ownedBy(other)),
		cm("team-a", "workflow-other-context", ownedBy(app)),
		cm("team-a", "workflow-shop-context-", ownedBy(app)),
		cm("team-a", "workflow-shop-context-abc", ownedBy(app)),
		cm("team-a", "workflow-shop-context-ab12xy", ownedBy(app)),
		cm("team-a", "workflow-shop-contextxab12x", ownedBy(app)),
	}
	cases := []struct {
		name, refNS, refName string
		want                 map[string]string
	}{
		{"own context", "team-a", "workflow-shop-context", map[string]string{"vars": `{"from":"team-a/workflow-shop-context"}`}},
		{"own context with engine suffix", "team-a", "workflow-shop-context-ab12x", map[string]string{"vars": `{"from":"team-a/workflow-shop-context-ab12x"}`}},
		{"empty namespace means the app's", "", "workflow-shop-context", map[string]string{"vars": `{"from":"team-a/workflow-shop-context"}`}},
		{"another namespace is read as the app's", "vela-system", "workflow-shop-context", map[string]string{"vars": `{"from":"team-a/workflow-shop-context"}`}},
		{"unrelated name", "team-a", "platform-settings", nil},
		{"not controlled by the app", "team-a", "workflow-shop-context-zz9zz", nil},
		{"controlled by another app UID", "team-a", "workflow-shop-context-qq1qq", nil},
		{"another app's context name", "team-a", "workflow-other-context", nil},
		{"suffix with no characters", "team-a", "workflow-shop-context-", nil},
		{"suffix too short", "team-a", "workflow-shop-context-abc", nil},
		{"suffix too long", "team-a", "workflow-shop-context-ab12xy", nil},
		{"suffix without its dash", "team-a", "workflow-shop-contextxab12x", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1beta1.AddToScheme(scheme))
			require.NoError(t, corev1.AddToScheme(scheme))
			rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "shop-v1", Namespace: "team-a"}}
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append([]client.Object{rev}, objects...)...).WithStatusSubresource(rev).Build()
			h := &AppHandler{Client: cli, app: app}
			h.UpdateApplicationRevisionStatus(context.Background(), rev, &common.WorkflowStatus{
				ContextBackend: &corev1.ObjectReference{Namespace: tc.refNS, Name: tc.refName}})
			require.Equal(t, tc.want, rev.Status.WorkflowContext)
		})
	}
}
