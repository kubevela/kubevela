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
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/accessrules"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// readCounter counts the reads that reach the API server.
type readCounter struct {
	client.Client
	reads int
}

func (c *readCounter) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.reads++
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *readCounter) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	c.reads++
	return c.Client.List(ctx, list, opts...)
}

// In namespace scope a ref-objects selector resolves only namespaced objects in the
// Application's namespace. A cluster-scoped kind (a ClusterRole here; a ResourceTracker, which
// holds other tenants' rendered manifests, the same way) is refused before any read, by name
// and by label, unless --legacy-ref-objects-cluster-scoped keeps the old behaviour.
func TestNamespaceScopeRefusesClusterScopedKinds(t *testing.T) {
	ctx := context.Background()
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "scope-test-role", Labels: map[string]string{"scope-test": "yes"}}}
	require.NoError(t, client.IgnoreAlreadyExists(k8sClient.Create(ctx, role)))
	selectors := map[string]v1alpha1.ObjectReferrer{
		"by name": {ObjectTypeIdentifier: v1alpha1.ObjectTypeIdentifier{Resource: "clusterrole"},
			ObjectSelector: v1alpha1.ObjectSelector{Name: "scope-test-role"}},
		"by label": {ObjectTypeIdentifier: v1alpha1.ObjectTypeIdentifier{Resource: "clusterrole"},
			ObjectSelector: v1alpha1.ObjectSelector{LabelSelector: map[string]string{"scope-test": "yes"}}},
	}
	defer func(scope string, mode legacy.Mode) {
		RefObjectsAvailableScope, LegacyRefObjectsClusterScoped = scope, mode
	}(RefObjectsAvailableScope, LegacyRefObjectsClusterScoped)
	RefObjectsAvailableScope = RefObjectsAvailableScopeNamespace

	for name, sel := range selectors {
		t.Run(name+", off", func(t *testing.T) {
			LegacyRefObjectsClusterScoped = legacy.Off
			cli := &readCounter{Client: k8sClient}
			objs, err := SelectRefObjectsForDispatch(ctx, cli, "test", "comp", sel)
			require.ErrorContains(t, err, "cluster-scoped ClusterRole")
			require.ErrorContains(t, err, "--legacy-ref-objects-cluster-scoped=audit")
			require.Empty(t, objs)
			require.Zero(t, cli.reads, "refused before any read")
		})
		for _, mode := range []legacy.Mode{legacy.Audit, legacy.On} {
			t.Run(name+", "+string(mode), func(t *testing.T) {
				LegacyRefObjectsClusterScoped = mode
				app := legacytest.Application("test", "app")
				appCtx, rec := legacytest.WithApplication(ctx, app)
				objs, err := SelectRefObjectsForDispatch(appCtx, k8sClient, "test", "comp", sel)
				require.NoError(t, err)
				require.Len(t, objs, 1)
				if mode == legacy.Audit {
					msgs := rec.On(app)
					require.Len(t, msgs, 1, "the use is reported on the Application")
					require.Contains(t, msgs[0], "--legacy-ref-objects-cluster-scoped=audit")
				} else {
					require.Empty(t, rec.On(app), "on is silent")
				}
			})
		}
	}

	t.Run("a cluster-scoped-access rule allows the kind", func(t *testing.T) {
		LegacyRefObjectsClusterScoped = legacy.Off
		scheme := runtime.NewScheme()
		require.NoError(t, clientgoscheme.AddToScheme(scheme))
		require.NoError(t, configv1alpha1.AddToScheme(scheme))
		rules := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test", Labels: map[string]string{"refs": "yes"}}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other", Labels: map[string]string{"refs": "no"}}},
			&configv1alpha1.Config{
				ObjectMeta: metav1.ObjectMeta{Name: "refs", Namespace: oam.SystemDefinitionNamespace},
				Spec: configv1alpha1.ConfigSpec{
					TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: accessrules.TemplateClusterScopedAccess},
					Properties: &runtime.RawExtension{Raw: []byte(`{"rules":[{"name":"refs","namespaces":{"matchLabels":{"refs":"yes"}},
						"refObjects":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`)},
				},
			}).Build()
		prevRules, prevGrants := accessrules.Default, renderscope.DefaultGrants
		accessrules.Default = accessrules.NewStore(func() client.Reader { return rules }, time.Second, nil)
		renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return rules }, time.Second)
		defer func() { accessrules.Default, renderscope.DefaultGrants = prevRules, prevGrants }()

		objs, err := SelectRefObjectsForDispatch(ctx, k8sClient, "test", "comp", selectors["by name"])
		require.NoError(t, err)
		require.Len(t, objs, 1)
		_, err = SelectRefObjectsForDispatch(ctx, k8sClient, "other", "comp", selectors["by name"])
		require.ErrorContains(t, err, "cluster-scoped ClusterRole", "a namespace the rule does not match")
	})

	t.Run("cluster scope is unchanged", func(t *testing.T) {
		RefObjectsAvailableScope = RefObjectsAvailableScopeCluster
		LegacyRefObjectsClusterScoped = legacy.Off
		objs, err := SelectRefObjectsForDispatch(ctx, k8sClient, "test", "comp", selectors["by name"])
		require.NoError(t, err)
		require.Len(t, objs, 1)
	})
}
