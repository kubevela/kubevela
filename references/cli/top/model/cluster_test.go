/*
Copyright 2022 The KubeVela Authors.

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

package model

import (
	"context"
	"testing"
	"time"

	clusterv1alpha1 "github.com/oam-dev/cluster-gateway/pkg/apis/cluster/v1alpha1"
	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/multicluster"
)

func TestClusterList_ToTableBody(t *testing.T) {
	clusterList := &ClusterList{{"local", "", "", "", ""}}
	assert.Equal(t, len(clusterList.ToTableBody()), 2)
	assert.Equal(t, clusterList.ToTableBody()[1], []string{"local", "", "", "", ""})
}

var _ = Describe("test cluster list", func() {
	ctx := context.WithValue(context.Background(), &CtxKeyAppName, "first-vela-app")
	ctx = context.WithValue(ctx, &CtxKeyNamespace, "default")

	It("list clusters", func() {
		clusterList, err := ListClusters(ctx, k8sClient)
		Expect(err).NotTo(HaveOccurred())
		Expect(len(clusterList.ToTableBody())).To(Equal(2))
		Expect(clusterList.ToTableBody()[1]).To(Equal([]string{"local", "", "Internal", "-", ""}))
	})
})

func TestListClustersContextDone(t *testing.T) {
	scheme := runtime.NewScheme()
	assert.NoError(t, v1beta1.AddToScheme(scheme))
	assert.NoError(t, corev1.AddToScheme(scheme))
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Status: common.AppStatus{AppliedResources: []common.ClusterObjectReference{
			{Cluster: "c1"}, {Cluster: "c2"},
		}},
	}
	secret := func(name string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: multicluster.ClusterGatewaySecretNamespace,
				Labels: map[string]string{clustercommon.LabelKeyClusterCredentialType: string(clusterv1alpha1.CredentialTypeX509Certificate)}},
			Data: map[string][]byte{"endpoint": []byte("https://" + name)},
		}
	}
	newCtx := func() context.Context {
		ctx := context.WithValue(context.Background(), &CtxKeyAppName, "app")
		return context.WithValue(ctx, &CtxKeyNamespace, "default")
	}
	base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(app, secret("c1"), secret("c2")).Build()
	timeoutCtx, cancel := context.WithTimeout(newCtx(), 100*time.Millisecond)
	defer cancel()
	blocking := interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Secret); ok && key.Name == "c2" {
				// cluster-gateway does not pass the caller's ctx down, so wait on the test's
				<-timeoutCtx.Done()
				return timeoutCtx.Err()
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})

	list, err := ListClusters(timeoutCtx, blocking)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, list)

	// a cluster that is simply not found is still skipped
	list, err = ListClusters(newCtx(), base)
	assert.NoError(t, err)
	assert.Len(t, list, 2)
	assert.NoError(t, base.Delete(context.Background(), secret("c2")))
	list, err = ListClusters(newCtx(), base)
	assert.NoError(t, err)
	assert.Len(t, list, 1)
}
