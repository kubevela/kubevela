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
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	v12 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	velaerrors "github.com/oam-dev/kubevela/pkg/utils/errors"
)

// withSharedConfigMaps gives app a shared-resource policy that shares ConfigMaps.
func withSharedConfigMaps(app *v1beta1.Application) *v1beta1.Application {
	app.Spec.Policies = []v1beta1.AppPolicy{{
		Name:       "shared",
		Type:       v1alpha1.SharedResourcePolicyType,
		Properties: &runtime.RawExtension{Raw: []byte(`{"rules":[{"selector":{"resourceTypes":["ConfigMap"]}}]}`)},
	}}
	return app
}

func renderedConfigMap(app, name string) *unstructured.Unstructured {
	cm := &unstructured.Unstructured{}
	cm.SetGroupVersionKind(v1.SchemeGroupVersion.WithKind("ConfigMap"))
	cm.SetName(name)
	cm.SetNamespace("default")
	cm.SetLabels(map[string]string{oam.LabelAppName: app, oam.LabelAppNamespace: "default"})
	return cm
}

// bareConfigMap is what a workflow kube.#Delete step passes: only the identity of the resource.
func bareConfigMap(name string) *unstructured.Unstructured {
	cm := &unstructured.Unstructured{}
	cm.SetGroupVersionKind(v1.SchemeGroupVersion.WithKind("ConfigMap"))
	cm.SetName(name)
	cm.SetNamespace("default")
	return cm
}

// An owner that joins the sharer list just before the last sharer deletes the resource must get it.
func TestResourceKeeperDeleteWhenASharerJoinsMeanwhile(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	joined := false
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if obj.GetName() == "target" && !joined {
				joined = true
				live := &v1.ConfigMap{}
				if err := c.Get(ctx, client.ObjectKeyFromObject(obj), live); err != nil {
					return err
				}
				if live.Annotations == nil {
					live.Annotations = map[string]string{}
				}
				live.Annotations[oam.AnnotationAppSharedBy] += ",default/late"
				if err := c.Update(ctx, live); err != nil {
					return err
				}
			}
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()
	_rk, err := NewResourceKeeper(ctx, cli, &v1beta1.Application{
		ObjectMeta: v12.ObjectMeta{Name: "app", Namespace: "default", Generation: 1},
	})
	r.NoError(err)
	r.NoError(cli.Create(ctx, &v1.ConfigMap{ObjectMeta: v12.ObjectMeta{
		Name: "target", Namespace: "default",
		Labels:      map[string]string{oam.LabelAppName: "app", oam.LabelAppNamespace: "default"},
		Annotations: map[string]string{oam.AnnotationAppSharedBy: "default/app"},
	}}))

	r.NoError(_rk.Delete(ctx, []*unstructured.Unstructured{bareConfigMap("target")}))

	r.True(joined, "the test must have raced the delete")
	got := &v1.ConfigMap{}
	r.NoError(cli.Get(ctx, types.NamespacedName{Namespace: "default", Name: "target"}, got), "a resource another owner now shares must survive")
	r.Equal("default/late", got.Annotations[oam.AnnotationAppSharedBy])
	r.Equal("late", got.Labels[oam.LabelAppName], "and is handed to that owner")
}

// A sharer joins and the resource is then removed before the delete is retried: nothing is left to do.
func TestResourceKeeperDeleteWhenTheResourceGoesMeanwhile(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	gone := false
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if obj.GetName() != "target" || gone {
				return c.Delete(ctx, obj, opts...)
			}
			gone = true
			live := &v1.ConfigMap{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), live); err != nil {
				return err
			}
			if err := c.Delete(ctx, live); err != nil {
				return err
			}
			return kerrors.NewConflict(v1.Resource("configmaps"), "target", nil)
		},
	}).Build()
	_rk, err := NewResourceKeeper(ctx, cli, &v1beta1.Application{
		ObjectMeta: v12.ObjectMeta{Name: "app", Namespace: "default", Generation: 1},
	})
	r.NoError(err)
	r.NoError(cli.Create(ctx, &v1.ConfigMap{ObjectMeta: v12.ObjectMeta{
		Name: "target", Namespace: "default",
		Labels:      map[string]string{oam.LabelAppName: "app", oam.LabelAppNamespace: "default"},
		Annotations: map[string]string{oam.AnnotationAppSharedBy: "default/app"},
	}}))
	r.NoError(_rk.Delete(ctx, []*unstructured.Unstructured{bareConfigMap("target")}))
	r.True(gone)
}

// Several apps share and delete the same ConfigMaps at once while app1 keeps them: they must
// survive, shared by app1 alone, and go when app1 lets go.
func TestResourceKeeperConcurrentSharedResourceChurn(t *testing.T) {
	const apps, configMaps, rounds = 4, 5, 20
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()

	appName := func(i int) string { return fmt.Sprintf("app%d", i) }
	cmName := func(i int) string { return fmt.Sprintf("shared-%d", i) }
	keepers := map[string]ResourceKeeper{}
	for i := 1; i <= apps; i++ {
		rk, err := NewResourceKeeper(ctx, cli, withSharedConfigMaps(&v1beta1.Application{
			ObjectMeta: v12.ObjectMeta{Name: appName(i), Namespace: "default", Generation: 1},
		}))
		r.NoError(err)
		keepers[appName(i)] = rk
	}
	// a write that keeps losing races fails with a conflict, which a reconcile retries
	eventually := func(do func() error) error {
		var err error
		for i := 0; i < 100; i++ {
			if err = do(); err == nil || !isConflict(err) {
				return err
			}
			time.Sleep(time.Millisecond)
		}
		return err
	}
	dispatch := func(app string) error {
		return eventually(func() error {
			var manifests []*unstructured.Unstructured
			for i := 0; i < configMaps; i++ {
				manifests = append(manifests, renderedConfigMap(app, cmName(i)))
			}
			return keepers[app].Dispatch(ctx, manifests, nil)
		})
	}
	remove := func(app string) error {
		return eventually(func() error {
			var manifests []*unstructured.Unstructured
			for i := 0; i < configMaps; i++ {
				manifests = append(manifests, bareConfigMap(cmName(i)))
			}
			return keepers[app].Delete(ctx, manifests)
		})
	}

	r.NoError(dispatch(appName(1)))
	var wg sync.WaitGroup
	errs := make(chan error, apps)
	start := make(chan struct{})
	for i := 2; i <= apps; i++ {
		wg.Add(1)
		go func(app string) {
			defer wg.Done()
			<-start
			for n := 0; n < rounds; n++ {
				if err := dispatch(app); err != nil {
					errs <- fmt.Errorf("%s dispatch: %w", app, err)
					return
				}
				if err := remove(app); err != nil {
					errs <- fmt.Errorf("%s delete: %w", app, err)
					return
				}
			}
		}(appName(i))
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		r.NoError(err)
	}

	for i := 0; i < configMaps; i++ {
		got := &v1.ConfigMap{}
		r.NoError(cli.Get(ctx, types.NamespacedName{Namespace: "default", Name: cmName(i)}, got), "%s must survive while app1 has it", cmName(i))
		r.Equal("default/app1", got.Annotations[oam.AnnotationAppSharedBy], "%s must be shared by app1 alone", cmName(i))
		r.Equal("app1", got.Labels[oam.LabelAppName], "%s must be app1's", cmName(i))
	}

	r.NoError(remove(appName(1)))
	for i := 0; i < configMaps; i++ {
		err := cli.Get(ctx, types.NamespacedName{Namespace: "default", Name: cmName(i)}, &v1.ConfigMap{})
		r.True(kerrors.IsNotFound(err), "%s must go with its last sharer, got %v", cmName(i), err)
	}
}

// isConflict reports whether err, or every error it aggregates, is a conflict.
func isConflict(err error) bool {
	var list velaerrors.ErrorList
	if !errors.As(err, &list) {
		return kerrors.IsConflict(err)
	}
	for _, e := range list {
		if !kerrors.IsConflict(e) {
			return false
		}
	}
	return true
}

// B disables sharing while A's stale handoff is in flight. Neither GC nor an
// explicit delete may delete the object once A no longer manages it.
func TestDeleteRetryAfterManagementChanges(t *testing.T) {
	for _, managedOnly := range []bool{true, false} {
		t.Run(fmt.Sprintf("managedOnly=%t", managedOnly), func(t *testing.T) {
			r := require.New(t)
			ctx := context.Background()
			raced := false
			cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if !raced && obj.GetName() == "target" {
						raced = true
						live := &v1.ConfigMap{}
						r.NoError(c.Get(ctx, client.ObjectKeyFromObject(obj), live))
						live.Annotations = nil
						live.Data = map[string]string{"sentinel": "owner-private"}
						r.NoError(c.Update(ctx, live))
						return kerrors.NewConflict(v1.Resource("configmaps"), obj.GetName(), nil)
					}
					return c.Update(ctx, obj, opts...)
				},
			}).Build()
			obj := renderedConfigMap("b", "target")
			obj.SetUID("same-uid")
			obj.SetAnnotations(map[string]string{oam.AnnotationAppSharedBy: "default/b,default/a"})
			r.NoError(cli.Create(ctx, obj))
			app := &v1beta1.Application{ObjectMeta: v12.ObjectMeta{Name: "a", Namespace: "default"}}
			mr := v1beta1.ManagedResource{}
			mr.APIVersion, mr.Kind = "v1", "ConfigMap"
			mr.Name, mr.Namespace = obj.GetName(), obj.GetNamespace()
			var err error
			if managedOnly {
				rt := &v1beta1.ResourceTracker{ObjectMeta: v12.ObjectMeta{Name: "gc-retry", Finalizers: []string{resourcetracker.Finalizer}}}
				rt.Spec.ManagedResources = []v1beta1.ManagedResource{mr}
				r.NoError(cli.Create(ctx, rt))
				r.NoError(cli.Delete(ctx, rt))
				r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(rt), rt))
				keeper := &resourceKeeper{Client: cli, app: app, cache: newResourceCache(cli, app)}
				keeper._currentRT = rt
				keeper.cache.registerResourceTrackers(rt)
				h := &gcHandler{resourceKeeper: keeper, cfg: newGCConfig()}
				done, waiting, sweepErr := h.Sweep(ctx)
				r.NoError(sweepErr)
				r.False(done)
				r.Len(waiting, 1)
				r.NoError(h.deleteManagedResource(ctx, mr, rt))
				done, waiting, sweepErr = h.Sweep(ctx)
				r.NoError(sweepErr)
				r.True(done)
				r.Empty(waiting)
				err = cli.Get(ctx, client.ObjectKeyFromObject(rt), &v1beta1.ResourceTracker{})
				r.True(kerrors.IsNotFound(err), "Sweep must release the tracker finalizer")
			} else {
				err = DeleteManagedResourceInApplication(ctx, cli, mr, obj.DeepCopy(), app)
				r.NoError(err)
			}
			r.True(raced)
			live := &v1.ConfigMap{}
			err = cli.Get(ctx, client.ObjectKeyFromObject(obj), live)
			r.NoError(err)
			r.Equal(types.UID("same-uid"), live.UID)
			r.Equal("b", live.Labels[oam.LabelAppName])
			r.Empty(live.Annotations)
			r.Equal("owner-private", live.Data["sentinel"])
		})
	}
}
