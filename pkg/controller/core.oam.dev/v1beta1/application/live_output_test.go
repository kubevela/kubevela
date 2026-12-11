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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// liveRead is one Get the live-workload read made: who it acted as, and where.
type liveRead struct {
	user, cluster, namespace, name string
}

// authenticateApplications turns AuthenticateApplication on, with the recorded
// user acting, for the length of the test.
func authenticateApplications(tb featuregatetesting.TB) {
	featuregatetesting.SetFeatureGateDuringTest(tb, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	old := auth.AuthenticationWithUser
	auth.AuthenticationWithUser = true
	tb.Cleanup(func() { auth.AuthenticationWithUser = old })
}

// With AuthenticateApplication on, the live workload handed to traits as
// context.output is read as the Application's requester, and only when the
// Application's resource tracker records it for the component. Its kind, name
// and cluster come from the Application's author, so neither guard can be
// skipped.
func TestReadTrackedWorkload(t *testing.T) {
	authenticateApplications(t)
	cases := map[string]struct {
		tracked      []v1beta1.ManagedResource
		nilKeeper    bool
		clusterLabel string
		wantRead     *liveRead
		wantNoOutput bool
	}{
		"tracked workload is read as the requester": {
			// The local cluster recorded blank, as a step naming no cluster does.
			tracked:  []v1beta1.ManagedResource{trackedConfigMap("shop", "", "team-b", "shop")},
			wantRead: &liveRead{user: "bob", cluster: "local", namespace: "team-b", name: "shop"},
		},
		"object of the same name the Application does not manage is not read": {
			wantNoOutput: true,
		},
		"tracked for another component is not read": {
			tracked:      []v1beta1.ManagedResource{trackedConfigMap("other", "", "team-b", "shop")},
			wantNoOutput: true,
		},
		"tracked in another namespace is not read": {
			tracked:      []v1beta1.ManagedResource{trackedConfigMap("shop", "", "team-a", "shop")},
			wantNoOutput: true,
		},
		"tracked object of another kind with the same name is not read": {
			tracked:      []v1beta1.ManagedResource{trackedKind("Secret", "shop", "", "team-b", "shop")},
			wantNoOutput: true,
		},
		"cluster named on the rendered workload must match the tracked one": {
			tracked:      []v1beta1.ManagedResource{trackedConfigMap("shop", "", "team-b", "shop")},
			clusterLabel: "east",
			wantNoOutput: true,
		},
		"cluster named on the rendered workload is where it is read": {
			tracked:      []v1beta1.ManagedResource{trackedConfigMap("shop", "east", "team-b", "shop")},
			clusterLabel: "east",
			wantRead:     &liveRead{user: "bob", cluster: "east", namespace: "team-b", name: "shop"},
		},
		"no resource keeper reads nothing": {
			nilKeeper:    true,
			wantNoOutput: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var reads []liveRead
			cli := fake.NewClientBuilder().WithScheme(common2.Scheme).
				WithObjects(configMap("team-b", "shop", nil)).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						r := liveRead{cluster: multicluster.ClusterNameInContext(ctx), namespace: key.Namespace, name: key.Name}
						if u, ok := request.UserFrom(ctx); ok && u != nil {
							r.user = u.GetName()
						}
						reads = append(reads, r)
						return c.Get(ctx, key, obj, opts...)
					},
				}).Build()
			h := &AppHandler{Client: cli, app: &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
				Name: "shop", Namespace: "team-b",
				Annotations: map[string]string{oam.AnnotationApplicationUsername: "bob"},
			}}}
			if !tc.nilKeeper {
				h.resourceKeeper = componentReadsKeeper{managed: tc.tracked}
			}

			workload := &unstructured.Unstructured{}
			workload.SetAPIVersion("v1")
			workload.SetKind("ConfigMap")
			workload.SetName("shop")
			if tc.clusterLabel != "" {
				oam.SetCluster(workload, tc.clusterLabel)
			}
			ctxData := &velaprocess.ContextData{AppName: "shop", CompName: "shop", Namespace: "team-b", Cluster: "local"}

			// The reconciler's own context names no user: that is the case the guard exists for.
			out, refused, err := h.readTrackedWorkload(context.Background(), appfile.NewBasicContext(*ctxData, nil), workload, ctxData)
			require.NoError(t, err)
			if tc.wantNoOutput {
				require.Nil(t, out)
				require.Equal(t, liveOutputNotRecorded, refused, "the caller is told why there is no live workload")
				require.Empty(t, reads, "an untracked object must not be read at all")
				return
			}
			require.NotNil(t, out)
			require.Empty(t, refused)
			require.Equal(t, []liveRead{*tc.wantRead}, reads)
		})
	}
}

// trackedKind is trackedConfigMap for an object of another kind.
func trackedKind(kind, component, cluster, ns, name string) v1beta1.ManagedResource {
	mr := trackedConfigMap(component, cluster, ns, name)
	mr.Kind = kind
	return mr
}

// componentReadsKeeper answers only what the live-workload read asks of a
// resource keeper.
type componentReadsKeeper struct {
	resourcekeeper.ResourceKeeper
	managed []v1beta1.ManagedResource
}

// RecordedComponentResources is what the fake records for component: it keeps
// no history.
func (k componentReadsKeeper) RecordedComponentResources(component string) []v1beta1.ManagedResource {
	var out []v1beta1.ManagedResource
	for _, mr := range k.managed {
		if mr.Component == component {
			out = append(out, mr)
		}
	}
	return out
}

// AppliesOver accepts every object the fake records.
func (k componentReadsKeeper) AppliesOver(_ v1beta1.ManagedResource, _, _ *unstructured.Unstructured) bool {
	return true
}

func trackedConfigMap(component, cluster, ns, name string) v1beta1.ManagedResource {
	return v1beta1.ManagedResource{
		ClusterObjectReference: common.ClusterObjectReference{Cluster: cluster,
			ObjectReference: corev1.ObjectReference{APIVersion: "v1", Kind: "ConfigMap", Namespace: ns, Name: name}},
		OAMObjectReference: common.OAMObjectReference{Component: component},
	}
}

func configMap(ns, name string, labels map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels}}
}
