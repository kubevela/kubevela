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

package component

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// asRequester has h's vela-agent act through the impersonating transport, as vela-core does,
// and lets user manage ConfigMaps alone in h's namespace.
func asRequester(t *testing.T, h *hub, user string) {
	ctx := context.Background()
	cfg := rest.CopyConfig(testConfig)
	cfg.Wrap(auth.NewImpersonatingRoundTripper)
	cli, err := client.New(cfg, client.Options{Scheme: common.Scheme})
	require.NoError(t, err)
	h.reconc.Client = cli
	require.NoError(t, testClient.Create(ctx, &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "configmaps", Namespace: h.ns},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"*"}}},
	}))
	require.NoError(t, testClient.Create(ctx, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "configmaps", Namespace: h.ns},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "configmaps"},
		Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user}},
	}))
}

func requestedBy(user string) func(*v1alpha1.Component) {
	return func(c *v1alpha1.Component) { c.Spec.Requester = &v1alpha1.ComponentRequester{User: user} }
}

func secretObj(ns, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Secret",
		"metadata":   map[string]interface{}{"name": name, "namespace": ns},
		"stringData": map[string]interface{}{"k": "v"},
	}}
}

// What a Component carries is applied as its requester, so this cluster's RBAC bounds it:
// what the requester may write is applied, and what they may not is refused and reported.
func TestAppliesAsTheRequester(t *testing.T) {
	ctx := context.Background()
	h := newHub(t)
	asRequester(t, h, "bob")

	h.dispatch(h.component("backend", 1, ready(h, "yes"), requestedBy("bob")))
	h.settle("backend")
	require.NotNil(t, h.configMap("settings"), "bob may write ConfigMaps")
	require.Equal(t, metav1.ConditionTrue, h.condition("backend", ConditionApplied).Status)

	h.dispatch(h.component("backend", 2, append(ready(h, "yes"), rendered{obj: secretObj(h.ns, "token"), role: "trait"}), requestedBy("bob")))
	_, err := h.reconc.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: h.ns, Name: "backend"}})
	require.Error(t, err)
	applied := h.condition("backend", ConditionApplied)
	require.Equal(t, metav1.ConditionFalse, applied.Status)
	require.Contains(t, applied.Message, "forbidden", "the refusal is reported on the Component")
	err = testClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: "token"}, &corev1.Secret{})
	require.True(t, kerrors.IsNotFound(err), "bob may not write Secrets, so nothing wrote it")
}

// Without a requester, vela-agent applies as itself.
func TestAppliesAsItselfWithoutARequester(t *testing.T) {
	h := newHub(t)
	asRequester(t, h, "bob")
	h.dispatch(h.component("backend", 1, append(ready(h, "yes"), rendered{obj: secretObj(h.ns, "token"), role: "trait"}), nil))
	h.settle("backend")
	require.Equal(t, metav1.ConditionTrue, h.condition("backend", ConditionApplied).Status)
}

// A tombstone collects as the requester too.
func TestCollectsAsTheRequester(t *testing.T) {
	h := newHub(t)
	asRequester(t, h, "alice")
	h.dispatch(h.component("backend", 1, ready(h, "yes"), nil))
	h.settle("backend")

	h.dispatch(h.component("backend", 2, nil, func(c *v1alpha1.Component) {
		c.Spec.Delete = true
		c.Spec.Payload = nil
		c.Spec.Health = v1alpha1.ComponentHealth{}
		c.Spec.Observe = nil
		c.Spec.Requester = &v1alpha1.ComponentRequester{User: "mallory"}
	}))
	_, _ = h.reconc.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: h.ns, Name: "backend"}})
	require.NotNil(t, h.configMap("settings"), "mallory may not delete it")
	applied := h.condition("backend", ConditionApplied)
	require.Equal(t, metav1.ConditionFalse, applied.Status)
	require.Contains(t, applied.Message, "forbidden", "the refusal is reported on the Component")
}
