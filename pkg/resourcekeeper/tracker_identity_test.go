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
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// writeLog records, for every write the keeper sends, the user its context carried. With
// impersonation on, that user is who the API server authorizes the write as; no user means the
// controller itself.
type writeLog struct {
	mu     sync.Mutex
	writes []loggedWrite
}

type loggedWrite struct {
	verb, kind, name, user string
}

func (l *writeLog) add(ctx context.Context, verb string, obj client.Object) {
	w := loggedWrite{verb: verb, kind: "ConfigMap", name: obj.GetName()}
	if _, ok := obj.(*v1beta1.ResourceTracker); ok {
		w.kind = "ResourceTracker"
	}
	if u, ok := request.UserFrom(ctx); ok && u != nil {
		w.user = u.GetName()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writes = append(l.writes, w)
}

func (l *writeLog) of(kind string) []loggedWrite {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []loggedWrite
	for _, w := range l.writes {
		if w.kind == kind {
			out = append(out, w)
		}
	}
	return out
}

func (l *writeLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writes = nil
}

// newAuthoredKeeper returns a keeper for an app whose requester is the user "app-dev", on a
// client that logs who each write goes out as.
func newAuthoredKeeper(t *testing.T, policies Policies) (*resourceKeeper, client.Client, *writeLog) {
	log := &writeLog{}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			log.add(ctx, "create", obj)
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			log.add(ctx, "update", obj)
			return c.Update(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			log.add(ctx, "patch", obj)
			return c.Patch(ctx, obj, patch, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			log.add(ctx, "delete", obj)
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()
	rk, err := newAppKeeper(context.Background(), cli, &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default", Generation: 1},
	}, policies, Options{
		Requester: func(ctx context.Context) context.Context {
			return request.WithUser(ctx, &user.DefaultInfo{Name: "app-dev"})
		},
	})
	require.NoError(t, err)
	return rk.(*resourceKeeper), cli, log
}

func identityConfigMap(name string) *unstructured.Unstructured {
	cm := &unstructured.Unstructured{}
	cm.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("ConfigMap"))
	cm.SetName(name)
	cm.SetNamespace("default")
	return cm
}

// State-keep runs as the requester to re-apply the owner's resources. When it drops the record
// of an apply-once resource that was deleted outside KubeVela, that tracker update must go out
// as the keeper: the requester has no rights on ResourceTrackers.
func TestStateKeepRemovesStaleRecordAsSelf(t *testing.T) {
	r := require.New(t)
	rk, cli, log := newAuthoredKeeper(t, Policies{ApplyOnce: &v1alpha1.ApplyOncePolicySpec{
		Enable: true,
		Rules: []v1alpha1.ApplyOncePolicyRule{{
			Selector: v1alpha1.ResourcePolicyRuleSelector{ResourceTypes: []string{"ConfigMap"}},
			Strategy: &v1alpha1.ApplyOnceStrategy{Path: []string{"*"}},
		}},
	}})
	ctx := context.Background()
	r.NoError(rk.Dispatch(ctx, []*unstructured.Unstructured{identityConfigMap("cm-once")}, nil))
	r.Len(rk._currentRT.Spec.ManagedResources, 1)
	// state-keep runs on a later reconcile, with the tracker as the API server stores it
	r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(rk._currentRT), rk._currentRT))

	// the resource is deleted by hand, so its record points at nothing
	r.NoError(cli.Delete(ctx, identityConfigMap("cm-once")))
	log.reset()

	r.NoError(rk.StateKeep(ctx))

	trackerWrites := log.of("ResourceTracker")
	r.Len(trackerWrites, 1, "state-keep removes the stale record with one tracker update")
	r.Equal(loggedWrite{verb: "update", kind: "ResourceTracker", name: rk._currentRT.Name}, trackerWrites[0],
		"the tracker update carries no user")
	r.Empty(log.of("ConfigMap"), "an apply-once resource deleted by hand is not created again")

	stored := &v1beta1.ResourceTracker{}
	r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(rk._currentRT), stored))
	r.Empty(stored.Spec.ManagedResources)
}

// A workflow step calls Delete with the requester already in ctx. The live object is deleted as
// the requester; marking its record deleted in the tracker must go out as the keeper.
func TestDeleteMarksRecordAsSelf(t *testing.T) {
	r := require.New(t)
	rk, cli, log := newAuthoredKeeper(t, Policies{})
	ctx := context.Background()
	authorCtx := request.WithUser(ctx, &user.DefaultInfo{Name: "app-dev"})
	r.NoError(rk.Dispatch(authorCtx, []*unstructured.Unstructured{identityConfigMap("cm-del")}, nil))
	log.reset()

	r.NoError(rk.Delete(authorCtx, []*unstructured.Unstructured{identityConfigMap("cm-del")}))

	trackerWrites := log.of("ResourceTracker")
	r.Len(trackerWrites, 1, "delete marks the record with one tracker update")
	r.Equal(loggedWrite{verb: "update", kind: "ResourceTracker", name: rk._currentRT.Name}, trackerWrites[0],
		"the tracker update carries no user")
	r.Equal([]loggedWrite{{verb: "delete", kind: "ConfigMap", name: "cm-del", user: "app-dev"}}, log.of("ConfigMap"),
		"the live object is still deleted as the requester")

	r.Len(rk._currentRT.Spec.ManagedResources, 1)
	r.True(rk._currentRT.Spec.ManagedResources[0].Deleted)
	err := cli.Get(ctx, client.ObjectKeyFromObject(identityConfigMap("cm-del")), &corev1.ConfigMap{})
	r.True(kerrors.IsNotFound(err))
}
