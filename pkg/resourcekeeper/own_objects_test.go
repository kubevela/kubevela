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

package resourcekeeper

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// identities records who each write to a ConfigMap was made as: the user, or "keeper".
type identities struct {
	mu sync.Mutex
	as map[string]string
}

func (i *identities) note(ctx context.Context, verb string, obj client.Object) {
	if _, ok := obj.(*unstructured.Unstructured); !ok || obj.GetObjectKind().GroupVersionKind().Kind != "ConfigMap" {
		return
	}
	who := "keeper"
	if u, ok := request.UserFrom(ctx); ok && u != nil {
		who = u.GetName()
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.as[verb+" "+obj.GetName()] = who
}

func (i *identities) funcs() interceptor.Funcs {
	return interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			i.note(ctx, "write", obj)
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			i.note(ctx, "write", obj)
			return c.Update(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			i.note(ctx, "write", obj)
			return c.Patch(ctx, obj, p, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			i.note(ctx, "delete", obj)
			return c.Delete(ctx, obj, opts...)
		},
	}
}

// The objects the owner names as its own are written and deleted as the keeper, whatever
// Requester says; the rest as the requester.
func TestOwnObjectsAreWrittenAsTheKeeper(t *testing.T) {
	defer func(p float64) { MarkWithProbability = p }(MarkWithProbability)
	MarkWithProbability = 1.0
	ctx := context.Background()
	seen := &identities{as: map[string]string{}}
	base := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	cli := interceptor.NewClient(base, seen.funcs())
	opts := Options{
		Requester: func(ctx context.Context) context.Context {
			return request.WithUser(ctx, &user.DefaultInfo{Name: "bob"})
		},
		OwnRecord: func(_ context.Context, mr v1beta1.ManagedResource) bool { return mr.Name == "own" },
		OwnObject: func(_ context.Context, obj *unstructured.Unstructured) bool { return obj.GetName() == "own" },
	}
	keeper := func(gen int64) ResourceKeeper {
		rk, err := New(ctx, cli, owner(gen, false), Policies{}, opts)
		require.NoError(t, err)
		return rk
	}

	withData := func(name string) *unstructured.Unstructured {
		cm := beforeDeleteConfigMap(name)
		cm.Object["data"] = map[string]interface{}{"k": "v"}
		return cm
	}
	require.NoError(t, keeper(1).Dispatch(ctx, []*unstructured.Unstructured{withData("own"), withData("asked")}, nil))
	require.Equal(t, "keeper", seen.as["write own"], "the owner's own object is applied as the keeper")
	require.Equal(t, "bob", seen.as["write asked"])

	// Drift, so state keep has something to correct.
	for _, name := range []string{"own", "asked"} {
		live := &corev1.ConfigMap{}
		require.NoError(t, base.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, live))
		live.Data = map[string]string{"k": "drifted"}
		require.NoError(t, base.Update(ctx, live))
	}
	seen.as = map[string]string{}
	require.NoError(t, keeper(1).StateKeep(ctx))
	require.Equal(t, "keeper", seen.as["write own"], "state keep re-applies the owner's own object as the keeper")
	require.Equal(t, "bob", seen.as["write asked"])

	require.NoError(t, keeper(2).Dispatch(ctx, nil, nil))
	finished := false
	for i := 0; i < 5 && !finished; i++ {
		var err error
		finished, _, err = keeper(2).GarbageCollect(ctx)
		require.NoError(t, err)
	}
	require.True(t, finished)
	require.Equal(t, "keeper", seen.as["delete own"], "collection deletes the owner's own object as the keeper")
	require.Equal(t, "bob", seen.as["delete asked"])
}

// An explicit delete of the owner's own object is made as the keeper too.
func TestOwnObjectsAreDeletedAsTheKeeper(t *testing.T) {
	ctx := context.Background()
	seen := &identities{as: map[string]string{}}
	cli := interceptor.NewClient(fake.NewClientBuilder().WithScheme(common.Scheme).Build(), seen.funcs())
	rk, err := New(ctx, cli, owner(1, false), Policies{}, Options{
		Requester: func(ctx context.Context) context.Context {
			return request.WithUser(ctx, &user.DefaultInfo{Name: "bob"})
		},
		OwnObject: func(_ context.Context, obj *unstructured.Unstructured) bool { return obj.GetName() == "own" },
	})
	require.NoError(t, err)
	require.NoError(t, rk.Dispatch(ctx, []*unstructured.Unstructured{beforeDeleteConfigMap("own"), beforeDeleteConfigMap("asked")}, nil))
	require.NoError(t, rk.Delete(ctx, []*unstructured.Unstructured{beforeDeleteConfigMap("own"), beforeDeleteConfigMap("asked")}))
	require.Equal(t, "keeper", seen.as["delete own"])
	require.Equal(t, "bob", seen.as["delete asked"])
}
