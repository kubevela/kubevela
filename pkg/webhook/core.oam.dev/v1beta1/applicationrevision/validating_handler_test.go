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

package applicationrevision

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
)

const controllerSA = "system:serviceaccount:vela-system:kubevela-vela-core"

func revision(mutate func(*v1beta1.ApplicationRevision)) *v1beta1.ApplicationRevision {
	r := &v1beta1.ApplicationRevision{
		TypeMeta: metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.ApplicationRevisionKind},
		ObjectMeta: metav1.ObjectMeta{Name: "shop-v1", Namespace: "team-a",
			Labels:          map[string]string{"app.oam.dev/name": "shop", "team": "a"},
			Annotations:     map[string]string{"note": "x"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: "shop", UID: "uid-1"}}},
	}
	r.Spec.Application.Name = "shop"
	if mutate != nil {
		mutate(r)
	}
	return r
}

func request(t *testing.T, op admissionv1.Operation, user string, groups []string, obj, old *v1beta1.ApplicationRevision) admission.Request {
	t.Helper()
	raw := func(o *v1beta1.ApplicationRevision) runtime.RawExtension {
		if o == nil {
			return runtime.RawExtension{}
		}
		bs, err := json.Marshal(o)
		require.NoError(t, err)
		return runtime.RawExtension{Raw: bs}
	}
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: op, UserInfo: authenticationv1.UserInfo{Username: user, Groups: groups},
		Object: raw(obj), OldObject: raw(old),
	}}
}

func handler() *ValidatingHandler {
	scheme := runtime.NewScheme()
	_ = v1beta1.AddToScheme(scheme)
	return &ValidatingHandler{Decoder: admission.NewDecoder(scheme), controllerUser: controllerSA}
}

// ApplicationRevisions are the controller's record of what it rendered, and it renders pinned
// Applications from them. Only the controller (and writers the operator lists) may create one,
// or change its spec, owners, labels or annotations: a revision's labels and annotations are
// read when it renders too.
func TestOnlyTheControllerWritesWhatRevisionsRenderFrom(t *testing.T) {
	defer func(m legacy.Mode, w []string) { LegacyRevisionWrites, RevisionWriters = m, w }(LegacyRevisionWrites, RevisionWriters)
	LegacyRevisionWrites = legacy.Off
	RevisionWriters = []string{"system:serviceaccount:velero:velero", "group:platform-restore"}
	h := handler()
	ctx := context.Background()
	tenant := "alice"

	allowed := func(req admission.Request) bool { return h.Handle(ctx, req).Allowed }

	require.True(t, allowed(request(t, admissionv1.Create, controllerSA, nil, revision(nil), nil)), "the controller creates revisions")
	require.False(t, allowed(request(t, admissionv1.Create, tenant, nil, revision(nil), nil)), "a tenant cannot hand-make one")
	require.True(t, allowed(request(t, admissionv1.Create, "system:serviceaccount:velero:velero", nil, revision(nil), nil)), "a listed writer (a restore)")
	require.True(t, allowed(request(t, admissionv1.Create, "bob", []string{"platform-restore"}, revision(nil), nil)), "a listed group")

	for name, m := range map[string]func(*v1beta1.ApplicationRevision){
		"spec":            func(r *v1beta1.ApplicationRevision) { r.Spec.Application.Name = "other" },
		"owners":          func(r *v1beta1.ApplicationRevision) { r.OwnerReferences[0].UID = "uid-2" },
		"app label":       func(r *v1beta1.ApplicationRevision) { r.Labels["app.oam.dev/name"] = "checkout" },
		"app label gone":  func(r *v1beta1.ApplicationRevision) { delete(r.Labels, "app.oam.dev/name") },
		"other label":     func(r *v1beta1.ApplicationRevision) { r.Labels["team"] = "b" },
		"new label":       func(r *v1beta1.ApplicationRevision) { r.Labels["tier"] = "web" },
		"annotation":      func(r *v1beta1.ApplicationRevision) { r.Annotations["note"] = "y" },
		"annotation gone": func(r *v1beta1.ApplicationRevision) { r.Annotations = nil },
	} {
		req := request(t, admissionv1.Update, tenant, nil, revision(m), revision(nil))
		require.False(t, allowed(req), "a tenant cannot change the %s", name)
		require.True(t, allowed(request(t, admissionv1.Update, controllerSA, nil, revision(m), revision(nil))), "the controller can change the %s", name)
	}
	require.True(t, allowed(request(t, admissionv1.Update, tenant, nil, revision(nil), revision(nil))), "an update that changes none of them")
	require.True(t, allowed(request(t, admissionv1.Delete, tenant, nil, nil, revision(nil))), "deletes are not checked")
}

func TestRevisionWritesLegacyModes(t *testing.T) {
	defer func(m legacy.Mode) { LegacyRevisionWrites = m }(LegacyRevisionWrites)
	h := handler()
	req := request(t, admissionv1.Create, "alice", nil, revision(nil), nil)

	LegacyRevisionWrites = legacy.Off
	resp := h.Handle(context.Background(), req)
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "--legacy-revision-writes=audit")

	LegacyRevisionWrites = legacy.Audit
	resp = h.Handle(context.Background(), req)
	require.True(t, resp.Allowed)
	require.NotEmpty(t, resp.Warnings, "audit warns the writer")

	LegacyRevisionWrites = legacy.On
	resp = h.Handle(context.Background(), req)
	require.True(t, resp.Allowed)
	require.Empty(t, resp.Warnings)
}

func controlled(r *v1beta1.ApplicationRevision) {
	yes := true
	r.OwnerReferences = []metav1.OwnerReference{{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: "shop", UID: "uid-1", Controller: &yes}}
}

// A rollback (vela revision rollback, run by a user) copies a revision the controller made,
// under a new name and publishVersion, owned by the same Application. Its content is the
// controller's, so the copy is admitted; anything else a user creates is not.
func TestARollbackCopyOfAControllerRevisionIsAdmitted(t *testing.T) {
	defer func(m legacy.Mode, w []string) { LegacyRevisionWrites, RevisionWriters = m, w }(LegacyRevisionWrites, RevisionWriters)
	LegacyRevisionWrites, RevisionWriters = legacy.Off, nil
	genuine := revision(controlled)
	genuine.Spec.Application.Spec.Components = nil
	h := handler()
	scheme := runtime.NewScheme()
	_ = v1beta1.AddToScheme(scheme)
	h.Reader = fake.NewClientBuilder().WithScheme(scheme).WithObjects(genuine).Build()
	allowed := func(r admission.Request) bool { return h.Handle(context.Background(), r).Allowed }

	copyOf := revision(func(r *v1beta1.ApplicationRevision) {
		controlled(r)
		r.Name = "shop-v3"
		r.Annotations["app.oam.dev/publishVersion"] = "rollback-1"
	})
	require.True(t, allowed(request(t, admissionv1.Create, "alice", nil, copyOf, nil)), "a copy of the controller's revision")

	edited := copyOf.DeepCopy()
	edited.Spec.Application.Name = "other"
	require.False(t, allowed(request(t, admissionv1.Create, "alice", nil, edited, nil)), "a copy with another spec")

	relabelled := copyOf.DeepCopy()
	relabelled.Labels["team"] = "b"
	require.False(t, allowed(request(t, admissionv1.Create, "alice", nil, relabelled, nil)), "a copy with other labels")

	annotated := copyOf.DeepCopy()
	annotated.Annotations["note"] = "y"
	require.False(t, allowed(request(t, admissionv1.Create, "alice", nil, annotated, nil)), "a copy with other annotations")

	otherOwner := copyOf.DeepCopy()
	otherOwner.OwnerReferences[0].UID = "uid-2"
	require.False(t, allowed(request(t, admissionv1.Create, "alice", nil, otherOwner, nil)), "a copy owned by another Application")

	unowned := copyOf.DeepCopy()
	unowned.OwnerReferences = nil
	require.False(t, allowed(request(t, admissionv1.Create, "alice", nil, unowned, nil)), "an unowned copy")

	handmade := revision(func(r *v1beta1.ApplicationRevision) { r.Name = "shop-v9" })
	handmade.Spec.Application.Name = "evil"
	require.False(t, allowed(request(t, admissionv1.Create, "alice", nil, handmade, nil)), "a revision no controller revision matches")
}

// The garbage collector removes owner references when an Application is deleted with
// --cascade=orphan. Removing an owner only makes a revision less trusted (a pinned Application
// no longer renders from it), so it is admitted; adding or changing one is not.
func TestRemovingOwnerReferencesIsAdmitted(t *testing.T) {
	defer func(m legacy.Mode) { LegacyRevisionWrites = m }(LegacyRevisionWrites)
	LegacyRevisionWrites = legacy.Off
	h := handler()
	allowed := func(r admission.Request) bool { return h.Handle(context.Background(), r).Allowed }
	gc := "system:serviceaccount:kube-system:generic-garbage-collector"

	old := revision(controlled)
	orphaned := old.DeepCopy()
	orphaned.OwnerReferences = nil
	require.True(t, allowed(request(t, admissionv1.Update, gc, nil, orphaned, old)))

	changed := old.DeepCopy()
	changed.OwnerReferences[0].UID = "uid-2"
	require.False(t, allowed(request(t, admissionv1.Update, gc, nil, changed, old)))

	added := orphaned.DeepCopy()
	require.False(t, allowed(request(t, admissionv1.Update, gc, nil, old, added)), "adding an owner back")
}

func TestCanonicalReferredObjectsKeepNumbersAsWritten(t *testing.T) {
	objs := func(raw string) []common.ReferredObject {
		return []common.ReferredObject{{RawExtension: runtime.RawExtension{Raw: []byte(raw)}}}
	}
	a := canonicalReferredObjects(objs(`{"kind":"ConfigMap","data":{"n":9007199254740992}}`))
	b := canonicalReferredObjects(objs(`{"data":{"n":9007199254740993},"kind":"ConfigMap"}`))
	require.NotEqual(t, string(a[0].Raw), string(b[0].Raw))
	// keys are still sorted
	c := canonicalReferredObjects(objs(`{"kind":"ConfigMap","data":{"n":9007199254740993}}`))
	require.Equal(t, string(b[0].Raw), string(c[0].Raw))
}

// A pinned Application renders only from a revision its UID controls, so --legacy-revision-writes
// at audit or on never lets anyone but the controller and listed writers write the content of a
// revision an Application controls: not a create, and not an update of what it renders from.
// Other revisions are still written under the flag, as before.
func TestLegacyRevisionWritesKeepControlledRevisionsTheControllers(t *testing.T) {
	defer func(m legacy.Mode, w []string) { LegacyRevisionWrites, RevisionWriters = m, w }(LegacyRevisionWrites, RevisionWriters)
	RevisionWriters = []string{"system:serviceaccount:velero:velero"}
	h := handler()
	ctx := context.Background()
	for _, mode := range []legacy.Mode{legacy.Audit, legacy.On} {
		LegacyRevisionWrites = mode
		resp := h.Handle(ctx, request(t, admissionv1.Create, "alice", nil, revision(controlled), nil))
		require.False(t, resp.Allowed, "%s: a create controlled by an Application", mode)
		require.Contains(t, resp.Result.Message, "--revision-writers", mode)

		respec := revision(controlled)
		respec.Spec.Application.Name = "other"
		require.False(t, h.Handle(ctx, request(t, admissionv1.Update, "alice", nil, respec, revision(controlled))).Allowed,
			"%s: a spec change of a controlled revision", mode)
		relabel := revision(controlled)
		relabel.Labels["team"] = "b"
		require.False(t, h.Handle(ctx, request(t, admissionv1.Update, "alice", nil, relabel, revision(controlled))).Allowed,
			"%s: a label change of a controlled revision", mode)
		require.False(t, h.Handle(ctx, request(t, admissionv1.Update, "alice", nil, revision(controlled), revision(nil))).Allowed,
			"%s: making an Application a revision's controller", mode)
		orphaned := revision(func(r *v1beta1.ApplicationRevision) { r.OwnerReferences = nil })
		released := orphaned.DeepCopy()
		released.Spec.Application.Name = "other"
		require.False(t, h.Handle(ctx, request(t, admissionv1.Update, "alice", nil, released, revision(controlled))).Allowed,
			"%s: dropping the controller while changing the spec", mode)
		require.True(t, h.Handle(ctx, request(t, admissionv1.Update, "alice", nil, orphaned, revision(controlled))).Allowed,
			"%s: dropping the owner alone, as the garbage collector does", mode)

		require.True(t, h.Handle(ctx, request(t, admissionv1.Create, "alice", nil, revision(nil), nil)).Allowed,
			"%s: an uncontrolled revision is written as the flag says", mode)
		require.True(t, h.Handle(ctx, request(t, admissionv1.Create, "system:serviceaccount:velero:velero", nil, revision(controlled), nil)).Allowed,
			"%s: a listed writer restores controlled revisions", mode)
		require.True(t, h.Handle(ctx, request(t, admissionv1.Update, "alice", nil, revision(controlled), revision(controlled))).Allowed,
			"%s: an update that changes nothing it renders from", mode)
	}
}

// When vela-core's own identity is not resolved, the webhook cannot tell its writes from others',
// so a revision an Application controls follows --legacy-revision-writes like any other; with the
// identity resolved, it is refused in every mode.
func TestControlledRevisionsFollowTheFlagWithoutTheControllersIdentity(t *testing.T) {
	defer func(m legacy.Mode, w []string) { LegacyRevisionWrites, RevisionWriters = m, w }(LegacyRevisionWrites, RevisionWriters)
	RevisionWriters = nil
	ctx := context.Background()

	unresolved := handler()
	unresolved.controllerUser = ""
	rec := &legacytest.Recorder{}
	unresolved.Recorder = rec
	LegacyRevisionWrites = legacy.Audit
	resp := unresolved.Handle(ctx, request(t, admissionv1.Create, "kubernetes-admin", nil, revision(controlled), nil))
	require.True(t, resp.Allowed, "audit admits it")
	require.NotEmpty(t, resp.Warnings)
	require.Len(t, rec.Events(), 1, "and reports it")
	LegacyRevisionWrites = legacy.Off
	require.False(t, unresolved.Handle(ctx, request(t, admissionv1.Create, "kubernetes-admin", nil, revision(controlled), nil)).Allowed, "off refuses it")

	resolved := handler()
	LegacyRevisionWrites = legacy.On
	resp = resolved.Handle(ctx, request(t, admissionv1.Create, "alice", nil, revision(controlled), nil))
	require.False(t, resp.Allowed, "on does not cover it while the controller is known")
	require.Contains(t, resp.Result.Message, "whatever --legacy-revision-writes says")
}

// A controller reference of any group, kind or spelling can carry an Application's UID, so a
// revision with any controller is held to the controller-only rule in every mode of
// --legacy-revision-writes, before or after an update.
func TestAnyApplicationOwnerKeepsARevisionTheControllers(t *testing.T) {
	defer func(m legacy.Mode, w []string) { LegacyRevisionWrites, RevisionWriters = m, w }(LegacyRevisionWrites, RevisionWriters)
	RevisionWriters = nil
	h := handler()
	ctx := context.Background()
	yes := true
	owners := map[string][]metav1.OwnerReference{
		"a controller of kind application": {{APIVersion: "core.oam.dev/v1beta1", Kind: "application", Name: "shop", UID: "uid-1", Controller: &yes}},
		"an Application owner beside a controller of another kind": {
			{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: "shop", UID: "uid-1"},
			{APIVersion: "example.com/v1", Kind: "Foo", Name: "shop", UID: "uid-1", Controller: &yes}},
		"a controller of another group": {{APIVersion: "example.com/v1beta1", Kind: "Application", Name: "shop", UID: "uid-1", Controller: &yes}},
		"a controller of another kind":  {{APIVersion: "example.com/v1", Kind: "Foo", Name: "shop", UID: "uid-1", Controller: &yes}},
	}
	for _, mode := range []legacy.Mode{legacy.Audit, legacy.On} {
		LegacyRevisionWrites = mode
		for name, refs := range owners {
			with := func(r *v1beta1.ApplicationRevision) { r.OwnerReferences = refs }
			require.False(t, h.Handle(ctx, request(t, admissionv1.Create, "alice", nil, revision(with), nil)).Allowed,
				"%s: a create with %s", mode, name)
			require.True(t, h.Handle(ctx, request(t, admissionv1.Create, controllerSA, nil, revision(with), nil)).Allowed,
				"%s: the controller creates one with %s", mode, name)

			rekinded := revision(with)
			rekinded.Spec.Application.Name = "other"
			require.False(t, h.Handle(ctx, request(t, admissionv1.Update, "alice", nil, rekinded, revision(controlled))).Allowed,
				"%s: changing a controlled revision's owners to %s and its spec", mode, name)
		}
	}
}
