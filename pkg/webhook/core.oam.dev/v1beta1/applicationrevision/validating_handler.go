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

// Package applicationrevision guards what ApplicationRevisions render from.
//
// A revision is the controller's record of an Application as it rendered it, and the controller
// renders a pinned Application (app.oam.dev/publishVersion) from its revision instead of the
// live spec. ApplicationRevisions are namespaced and writable by the namespace's users, so this
// webhook keeps their content to the controller: only vela-core, and writers the operator
// lists (a backup tool restoring them), may create one or change its spec, owner references,
// labels or annotations, which a revision renders with too (its annotations reach every
// component's and trait's template, and a revision recorded without the Application's metadata
// takes its labels from them). Anyone may create a copy of a revision the same Application
// controls, as vela revision rollback does: its spec as the API server stores it, and its
// labels and annotations, the publishVersion aside. Status and deletes are not checked.
package applicationrevision

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/crossplane/crossplane-runtime/pkg/event"
	"github.com/kubevela/pkg/util/compression"
	admissionv1 "k8s.io/api/admission/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils"
)

var (
	// LegacyRevisionWrites is --legacy-revision-writes: whether others than the controller may
	// still write what a revision renders from. While vela-core's own identity is resolved it
	// never covers a revision an Application controls, which a pinned Application renders from.
	LegacyRevisionWrites = legacy.Audit
	// RevisionWriters is --revision-writers: users, or groups as group:<name>, besides the
	// controller that may write ApplicationRevisions, such as a backup tool's account.
	RevisionWriters []string
)

// groupPrefix marks a --revision-writers entry that names a group.
const groupPrefix = "group:"

const (
	flagRevisionWrites = "revision-writes"
	appLabelPrefix     = "app.oam.dev/"
)

// ValidatingHandler checks ApplicationRevision creates and updates.
type ValidatingHandler struct {
	Decoder admission.Decoder
	// Reader reads the revisions a rollback copies from. Nil admits no copy.
	Reader client.Reader
	// Recorder records the Warning Event an audited write reports. Nil records none.
	Recorder       event.Recorder
	controllerUser string
}

var _ admission.Handler = &ValidatingHandler{}

// Handle allows the controller and listed writers anything, and others only changes outside
// what a revision renders from.
func (h *ValidatingHandler) Handle(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation != admissionv1.Create && req.Operation != admissionv1.Update {
		return admission.Allowed("")
	}
	if h.trusted(req.UserInfo.Username, req.UserInfo.Groups) {
		return admission.Allowed("")
	}
	rev := &v1beta1.ApplicationRevision{}
	if err := h.Decoder.DecodeRaw(req.Object, rev); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	var changed string
	// controller is the revision's controller before or after the write, so an update cannot
	// drop control and change what it renders from in one request.
	controller := metav1.GetControllerOf(rev)
	if req.Operation == admissionv1.Create {
		if h.copiesAControllerRevision(ctx, rev) {
			return admission.Allowed("")
		}
		changed = "creates it"
	} else {
		old := &v1beta1.ApplicationRevision{}
		if err := h.Decoder.DecodeRaw(req.OldObject, old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if controller == nil {
			controller = metav1.GetControllerOf(old)
		}
		changed = renderedChange(old, rev)
		if changed == "" {
			return admission.Allowed("")
		}
	}
	detail := fmt.Sprintf("ApplicationRevision %s/%s: %s %s, but only the KubeVela controller may write what a revision renders from",
		rev.Namespace, rev.Name, req.UserInfo.Username, changed)
	if owner := controller; owner != nil && h.controllerUser != "" {
		// A pinned Application renders from a revision its Application controls, and a controller
		// reference of any group, kind or spelling can carry that Application's UID, so no mode of
		// --legacy-revision-writes covers a revision with a controller. Without vela-core's own
		// identity its writes cannot be told from others', so they follow the flag like any other
		// revision's.
		return admission.Denied(detail + fmt.Sprintf("; a revision controlled by %s %s is written only by the controller "+
			"and the writers --revision-writers lists, whatever --legacy-revision-writes says", owner.Kind, owner.Name))
	}
	if err := LegacyRevisionWrites.Check(ctx, h.Recorder, rev, flagRevisionWrites, detail); err != nil {
		return admission.Denied(err.Error())
	}
	if LegacyRevisionWrites == legacy.Audit {
		return admission.Allowed("").WithWarnings(detail + "; allowed by --legacy-revision-writes=audit, which is temporary")
	}
	return admission.Allowed("")
}

func (h *ValidatingHandler) trusted(user string, groups []string) bool {
	if user != "" && user == h.controllerUser {
		return true
	}
	for _, w := range RevisionWriters {
		if g, isGroup := strings.CutPrefix(w, groupPrefix); isGroup {
			if slices.Contains(groups, g) {
				return true
			}
		} else if w == user {
			return true
		}
	}
	return false
}

// renderedChange says which part of what a revision renders from an update changes, or "".
func renderedChange(old, rev *v1beta1.ApplicationRevision) string {
	switch {
	case !apiequality.Semantic.DeepEqual(old.Spec, rev.Spec):
		return "changes its spec"
	case !removesOwnersOnly(old.OwnerReferences, rev.OwnerReferences):
		return "changes its owner references"
	case !apiequality.Semantic.DeepEqual(appLabels(old.Labels), appLabels(rev.Labels)):
		return "changes its " + appLabelPrefix + "* labels"
	case !equalStrings(old.Labels, rev.Labels):
		return "changes its labels"
	case !equalStrings(old.Annotations, rev.Annotations):
		return "changes its annotations"
	}
	return ""
}

// removesOwnersOnly reports whether next keeps prev's owner references or only drops some, as
// the garbage collector does for an Application deleted with --cascade=orphan. Dropping an owner
// only makes a revision less trusted: a pinned Application renders from a revision its UID
// controls.
func removesOwnersOnly(prev, next []metav1.OwnerReference) bool {
	for _, n := range next {
		if !slices.ContainsFunc(prev, func(p metav1.OwnerReference) bool { return apiequality.Semantic.DeepEqual(p, n) }) {
			return false
		}
	}
	return true
}

// copiesAControllerRevision reports whether rev, created by someone other than the controller,
// is a copy of a revision the same Application controls, as vela revision rollback creates:
// controlled by that Application, labelled with its name, and with the spec, labels and
// annotations of an existing revision that Application's UID controls (see copiesSpec and
// copiesMetadata).
func (h *ValidatingHandler) copiesAControllerRevision(ctx context.Context, rev *v1beta1.ApplicationRevision) bool {
	owner := metav1.GetControllerOf(rev)
	if h.Reader == nil || owner == nil || owner.Kind != v1beta1.ApplicationKind ||
		owner.APIVersion != v1beta1.SchemeGroupVersion.String() || rev.Labels[oam.LabelAppName] != owner.Name {
		return false
	}
	revs := &v1beta1.ApplicationRevisionList{}
	if err := h.Reader.List(ctx, revs, client.InNamespace(rev.Namespace), client.MatchingLabels{oam.LabelAppName: owner.Name}); err != nil {
		klog.Warningf("[ApplicationRevisionValidatingHandler] cannot list the revisions of %s/%s to check a copy: %v", rev.Namespace, owner.Name, err)
		return false
	}
	for i := range revs.Items {
		r := &revs.Items[i]
		if c := metav1.GetControllerOf(r); r.Name != rev.Name && c != nil && c.UID == owner.UID && copiesMetadata(r, rev) && copiesSpec(r.Spec, rev.Spec) {
			return true
		}
	}
	return false
}

// copiesMetadata reports whether cp carries stored's labels and annotations, as a rollback
// copies them: only the publishVersion annotation, which the rollback sets, may differ.
func copiesMetadata(stored, cp *v1beta1.ApplicationRevision) bool {
	if !equalStrings(stored.Labels, cp.Labels) {
		return false
	}
	without := func(m map[string]string) map[string]string {
		out := maps.Clone(m)
		delete(out, oam.AnnotationPublishVersion)
		return out
	}
	return equalStrings(without(stored.Annotations), without(cp.Annotations))
}

// equalStrings reports whether a and b hold the same entries, nil and empty alike.
func equalStrings(a, b map[string]string) bool {
	return len(a) == len(b) && maps.Equal(a, b)
}

// copiesSpec reports whether cp is the stored revision spec, either as it is or as the API
// server stores it when it is written uncompressed. The controller compresses a revision's spec
// (featureGates.zstdApplicationRevision), and a compressed spec keeps the metadata the
// controller read the Application and definitions with (uid, resourceVersion, managedFields...).
// A copy written uncompressed has that embedded metadata pruned to the CRD schema before it
// reaches this webhook, and its referred objects re-serialized, so it is compared with the
// stored spec prepared the same way. Everything else, the embedded names, namespaces, labels and
// annotations included, must be equal. A copy written compressed is neither pruned nor
// re-serialized, so it must carry the stored payload as it is.
func copiesSpec(stored, cp v1beta1.ApplicationRevisionSpec) bool {
	if apiequality.Semantic.DeepEqual(stored, cp) {
		return true
	}
	if cp.Compression.Type != compression.Uncompressed || stored.DecodeError() != nil || cp.DecodeError() != nil {
		return false
	}
	cp.ReferredObjects = canonicalReferredObjects(cp.ReferredObjects)
	return apiequality.Semantic.DeepEqual(asServerPrunes(stored), cp)
}

// canonicalReferredObjects returns objs with each object's JSON re-encoded with its keys
// sorted, as the API server serializes an object it stores. The CRD keeps a referred object
// whole (x-kubernetes-preserve-unknown-fields), metadata included, but not its key order. An
// object that does not decode is kept as it is.
func canonicalReferredObjects(objs []common.ReferredObject) []common.ReferredObject {
	if objs == nil {
		return nil
	}
	out := make([]common.ReferredObject, len(objs))
	for i, o := range objs {
		out[i] = o
		var v interface{}
		dec := json.NewDecoder(bytes.NewReader(o.Raw))
		dec.UseNumber() // a number keeps its digits as written
		if err := dec.Decode(&v); err != nil || dec.More() {
			continue
		}
		if raw, err := json.Marshal(v); err == nil {
			out[i] = common.ReferredObject{RawExtension: runtime.RawExtension{Raw: raw}}
		}
	}
	return out
}

// asServerPrunes returns spec uncompressed, as the API server stores it when it is written
// uncompressed: the metadata of every typed object embedded in it cut to what the
// ApplicationRevision CRD schema keeps of an embedded object's metadata, and each referred
// object re-serialized (canonicalReferredObjects).
func asServerPrunes(spec v1beta1.ApplicationRevisionSpec) v1beta1.ApplicationRevisionSpec {
	s := spec.DeepCopy()
	s.Compression = v1beta1.ApplicationRevisionCompression{}
	s.ReferredObjects = canonicalReferredObjects(s.ReferredObjects)
	prune := func(m *metav1.ObjectMeta) {
		*m = metav1.ObjectMeta{Name: m.Name, Namespace: m.Namespace, Labels: m.Labels, Annotations: m.Annotations, Finalizers: m.Finalizers}
	}
	prune(&s.Application.ObjectMeta)
	for _, d := range s.ComponentDefinitions {
		if d != nil {
			prune(&d.ObjectMeta)
		}
	}
	for k, d := range s.WorkloadDefinitions {
		prune(&d.ObjectMeta)
		s.WorkloadDefinitions[k] = d
	}
	for _, d := range s.TraitDefinitions {
		if d != nil {
			prune(&d.ObjectMeta)
		}
	}
	for k, d := range s.PolicyDefinitions {
		prune(&d.ObjectMeta)
		s.PolicyDefinitions[k] = d
	}
	for _, d := range s.WorkflowStepDefinitions {
		if d != nil {
			prune(&d.ObjectMeta)
		}
	}
	for k, p := range s.Policies {
		prune(&p.ObjectMeta)
		s.Policies[k] = p
	}
	if s.Workflow != nil {
		prune(&s.Workflow.ObjectMeta)
	}
	return *s
}

func appLabels(labels map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range labels {
		if strings.HasPrefix(k, appLabelPrefix) {
			out[k] = v
		}
	}
	return out
}

// RegisterValidatingHandler registers the handler with the manager's webhook server.
func RegisterValidatingHandler(mgr manager.Manager) {
	mgr.GetWebhookServer().Register("/validating-core-oam-dev-v1beta1-applicationrevisions", &webhook.Admission{Handler: newValidatingHandler(mgr)})
}

// newValidatingHandler reads the revisions a copy is checked against from the API server, not
// the manager's cache: with sharding the cache holds only this shard's revisions, while the
// webhook admits the copies of every shard's.
func newValidatingHandler(mgr manager.Manager) *ValidatingHandler {
	h := &ValidatingHandler{Decoder: admission.NewDecoder(mgr.GetScheme()), Reader: mgr.GetAPIReader(),
		Recorder: event.NewAPIRecorder(mgr.GetEventRecorderFor("ApplicationRevision"))}
	if userInfo := utils.GetUserInfoFromConfig(mgr.GetConfig()); userInfo != nil {
		h.controllerUser = userInfo.Username
	} else {
		klog.Warning("[ApplicationRevisionValidatingHandler] could not resolve vela-core's own identity; " +
			"every ApplicationRevision write, vela-core's and those of revisions an Application controls included, " +
			"follows --legacy-revision-writes, and --revision-writers names who may write them under off")
	}
	return h
}
