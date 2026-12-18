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

package model

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// ctxAwareClient fails every read whose context is already done, the way a
// real API client does.
func ctxAwareClient(objs ...client.Object) client.Client {
	s := runtime.NewScheme()
	_ = v1.AddToScheme(s)
	_ = v1beta1.AddToScheme(s)
	return interceptor.NewClient(fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return c.List(ctx, list, opts...)
		},
	})
}

// The views fetch under a context that carries a timeout and is cancelled
// when the view stops. Every model call must pass it on: one that drops it
// can hang a refresh forever, and the view stops refreshing.
func TestModel_HonoursContext(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
	pod := &v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: "default"}}
	c := ctxAwareClient(app, pod)

	live := context.Background()
	live = context.WithValue(live, &CtxKeyAppName, "app")
	live = context.WithValue(live, &CtxKeyNamespace, "default")
	live = context.WithValue(live, &CtxKeyPod, "pod")
	live = context.WithValue(live, &CtxKeyCluster, "local")
	done, cancel := context.WithCancel(live)
	cancel()

	calls := map[string]func(ctx context.Context) error{
		"LoadApplication": func(ctx context.Context) error {
			_, err := LoadApplication(ctx, c, "app", "default")
			return err
		},
		"ApplicationResourceTopology": func(ctx context.Context) error {
			_, err := ApplicationResourceTopology(ctx, c, "app", "default")
			return err
		},
		"ListClusters": func(ctx context.Context) error {
			_, err := ListClusters(ctx, c)
			return err
		},
		"ListClusterNamespaces": func(ctx context.Context) error {
			_, err := ListClusterNamespaces(ctx, c)
			return err
		},
		"ListContainerOfPod": func(ctx context.Context) error {
			_, err := ListContainerOfPod(ctx, c, &rest.Config{Host: "http://127.0.0.1:1"})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			assert.ErrorIs(t, call(done), context.Canceled)
		})
	}
	t.Run("live context still works", func(t *testing.T) {
		assert.NoError(t, calls["LoadApplication"](live))
		assert.NoError(t, calls["ListContainerOfPod"](live))
	})
}

type ctxMarker struct{}

// markedClient records every read made with a context that does not carry
// ctxMarker, i.e. one that dropped the caller's context somewhere.
func markedClient(objs ...client.Object) (client.Client, func() []string) {
	s := runtime.NewScheme()
	_ = v1.AddToScheme(s)
	_ = v1beta1.AddToScheme(s)
	var mu sync.Mutex
	var dropped []string
	check := func(ctx context.Context, what string) {
		if ctx.Value(ctxMarker{}) == nil {
			mu.Lock()
			defer mu.Unlock()
			dropped = append(dropped, what)
		}
	}
	c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			check(ctx, fmt.Sprintf("get %T %s", obj, key))
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			check(ctx, fmt.Sprintf("list %T", list))
			return c.List(ctx, list, opts...)
		},
	})
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), dropped...)
	}
}

// Every read a model call makes, not just the first, must use the caller's
// context. The fixture has applied resources in a managed cluster and a
// resource tracker, so the downstream lookups (cluster, trackers, pod) run.
func TestModel_PassesContextToEveryRead(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
	app.Status.AppliedResources = []common.ClusterObjectReference{{
		Cluster:         "managed",
		ObjectReference: v1.ObjectReference{Kind: "Deployment", APIVersion: "apps/v1", Name: "web", Namespace: "ns1"},
	}}
	rt := &v1beta1.ResourceTracker{
		ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "default",
			Labels: map[string]string{"app.oam.dev/name": "app", "app.oam.dev/namespace": "default"}},
		Spec: v1beta1.ResourceTrackerSpec{Type: v1beta1.ResourceTrackerTypeRoot},
	}
	pod := &v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: "default"}}

	ctx := context.WithValue(context.Background(), ctxMarker{}, true)
	ctx = context.WithValue(ctx, &CtxKeyAppName, "app")
	ctx = context.WithValue(ctx, &CtxKeyNamespace, "default")
	ctx = context.WithValue(ctx, &CtxKeyPod, "pod")
	ctx = context.WithValue(ctx, &CtxKeyCluster, "local")

	calls := map[string]func(c client.Client) error{
		"ApplicationResourceTopology": func(c client.Client) error {
			_, err := ApplicationResourceTopology(ctx, c, "app", "default")
			return err
		},
		"ListClusters": func(c client.Client) error {
			_, err := ListClusters(ctx, c)
			return err
		},
		"ListClusterNamespaces": func(c client.Client) error {
			_, err := ListClusterNamespaces(ctx, c)
			return err
		},
		"ListContainerOfPod": func(c client.Client) error {
			_, err := ListContainerOfPod(ctx, c, &rest.Config{Host: "http://127.0.0.1:1"})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			c, dropped := markedClient(app.DeepCopy(), rt.DeepCopy(), pod.DeepCopy())
			assert.NoError(t, call(c))
			assert.Empty(t, dropped(), "reads made without the caller's context")
		})
	}
}
