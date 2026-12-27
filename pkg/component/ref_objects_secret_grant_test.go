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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// A Secret selected from another namespace needs the Secret's own read grant for the
// Application's namespace, as a Secret read from a template does; Applications in
// vela-system, Secrets in the Application's own namespace and other kinds select as before.
func TestARefObjectSecretFromAnotherNamespaceNeedsItsGrant(t *testing.T) {
	ctx := context.Background()
	for _, ns := range []string{"rs-app", "rs-other", "vela-system"} {
		require.NoError(t, client.IgnoreAlreadyExists(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})))
	}
	secret := func(ns, name string, annotations map[string]string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: annotations,
			Labels: map[string]string{"rs-test": ns}}}
	}
	for _, obj := range []client.Object{
		secret("rs-other", "plain", nil),
		secret("rs-other", "shared", map[string]string{renderscope.AnnotationReadableFrom: "rs-app"}),
		secret("rs-app", "own", nil),
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "rs-other", Name: "settings"}},
	} {
		require.NoError(t, client.IgnoreAlreadyExists(k8sClient.Create(ctx, obj)))
	}
	prev, prevMode := renderscope.DefaultGrants, renderscope.LegacyCrossNamespaceReads
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return k8sClient }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants, renderscope.LegacyCrossNamespaceReads = prev, prevMode })
	renderscope.LegacyCrossNamespaceReads = legacy.Off

	byName := func(resource, ns, name string) v1alpha1.ObjectReferrer {
		return v1alpha1.ObjectReferrer{ObjectTypeIdentifier: v1alpha1.ObjectTypeIdentifier{Resource: resource},
			ObjectSelector: v1alpha1.ObjectSelector{Namespace: ns, Name: name}}
	}
	byLabel := v1alpha1.ObjectReferrer{ObjectTypeIdentifier: v1alpha1.ObjectTypeIdentifier{Resource: "secret"},
		ObjectSelector: v1alpha1.ObjectSelector{Namespace: "rs-other", LabelSelector: map[string]string{"rs-test": "rs-other"}}}

	_, err := SelectRefObjectsForDispatch(ctx, k8sClient, "rs-app", "comp", byName("secret", "rs-other", "plain"))
	require.ErrorContains(t, err, "rs-other/plain")
	_, err = SelectRefObjectsForDispatch(ctx, k8sClient, "rs-app", "comp", byLabel)
	require.ErrorContains(t, err, "rs-other/plain", "a label selector is checked for each Secret it selects")

	for name, tc := range map[string]struct {
		appNs string
		sel   v1alpha1.ObjectReferrer
	}{
		"a Secret that grants the Application's namespace": {"rs-app", byName("secret", "rs-other", "shared")},
		"a Secret in the Application's own namespace":      {"rs-app", byName("secret", "", "own")},
		"a ConfigMap in another namespace":                 {"rs-app", byName("configmap", "rs-other", "settings")},
		"an Application in vela-system":                    {"vela-system", byName("secret", "rs-other", "plain")},
	} {
		t.Run(name, func(t *testing.T) {
			objs, err := SelectRefObjectsForDispatch(ctx, k8sClient, tc.appNs, "comp", tc.sel)
			require.NoError(t, err)
			require.Len(t, objs, 1)
		})
	}

	renderscope.LegacyCrossNamespaceReads = legacy.Audit
	objs, err := SelectRefObjectsForDispatch(ctx, k8sClient, "rs-app", "comp", byLabel)
	require.NoError(t, err, "--legacy-cross-namespace-reads=audit keeps the old behaviour")
	require.Len(t, objs, 2)
}

// An isolated namespace grants nothing to ref-objects in another namespace:
// not a Secret's own grant, not the cluster-wide ref-objects scope, and not
// --legacy-cross-namespace-reads. Its own Applications and those in
// vela-system still refer into it.
func TestRefObjectsFromAnIsolatedNamespace(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, client.IgnoreAlreadyExists(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "rs-locked", Annotations: map[string]string{renderscope.AnnotationIsolated: "true"}}})))
	for _, ns := range []string{"rs-app", "vela-system"} {
		require.NoError(t, client.IgnoreAlreadyExists(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})))
	}
	for _, obj := range []client.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "rs-locked", Name: "shared",
			Annotations: map[string]string{renderscope.AnnotationReadableFrom: "rs-app"}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "rs-locked", Name: "settings"}},
	} {
		require.NoError(t, client.IgnoreAlreadyExists(k8sClient.Create(ctx, obj)))
	}
	prev, prevMode, prevScope := renderscope.DefaultGrants, renderscope.LegacyCrossNamespaceReads, RefObjectsAvailableScope
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return k8sClient }, 0)
	t.Cleanup(func() {
		renderscope.DefaultGrants, renderscope.LegacyCrossNamespaceReads, RefObjectsAvailableScope = prev, prevMode, prevScope
	})
	byName := func(resource, name string) v1alpha1.ObjectReferrer {
		return v1alpha1.ObjectReferrer{ObjectTypeIdentifier: v1alpha1.ObjectTypeIdentifier{Resource: resource},
			ObjectSelector: v1alpha1.ObjectSelector{Namespace: "rs-locked", Name: name}}
	}

	for _, scope := range []string{RefObjectsAvailableScopeGlobal, RefObjectsAvailableScopeCluster} {
		for _, mode := range []legacy.Mode{legacy.Off, legacy.Audit, legacy.On} {
			RefObjectsAvailableScope, renderscope.LegacyCrossNamespaceReads = scope, mode
			for _, sel := range []v1alpha1.ObjectReferrer{byName("secret", "shared"), byName("configmap", "settings")} {
				_, err := SelectRefObjectsForDispatch(ctx, k8sClient, "rs-app", "comp", sel)
				require.ErrorContains(t, err, "is isolated", "%s scope, legacy reads %s, %s", scope, mode, sel.Resource)
			}
			for _, appNs := range []string{"rs-locked", "vela-system"} {
				objs, err := SelectRefObjectsForDispatch(ctx, k8sClient, appNs, "comp", byName("configmap", "settings"))
				require.NoError(t, err, appNs)
				require.Len(t, objs, 1)
			}
		}
	}
}
