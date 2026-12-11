/*
Copyright 2021 The KubeVela Authors.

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

package resourcetracker

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/crossplane/crossplane-runtime/pkg/meta"
	"github.com/kubevela/pkg/controller/sharding"
	"github.com/kubevela/pkg/util/compression"
	"github.com/pkg/errors"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/cache"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/monitor/metrics"
	"github.com/oam-dev/kubevela/pkg/oam"
	velaerrors "github.com/oam-dev/kubevela/pkg/utils/errors"
)

const (
	// Finalizer for resourcetracker to clean up recorded resources
	Finalizer = "resourcetracker.core.oam.dev/finalizer"
)

var (
	applicationResourceTrackerGroupVersionKind = schema.GroupVersionKind{
		Group:   "prism.oam.dev",
		Version: "v1alpha1",
		Kind:    "ApplicationResourceTracker",
	}
)

func getPublishVersion(obj client.Object) string {
	if obj.GetAnnotations() != nil {
		return obj.GetAnnotations()[oam.AnnotationPublishVersion]
	}
	return ""
}

func getRootResourceTrackerName(app *v1beta1.Application) string {
	return fmt.Sprintf("%s-%s", app.Name, app.Namespace)
}

func getCurrentResourceTrackerName(app *v1beta1.Application) string {
	return fmt.Sprintf("%s-v%d-%s", app.Name, app.GetGeneration(), app.Namespace)
}

func getComponentRevisionResourceTrackerName(app *v1beta1.Application) string {
	return fmt.Sprintf("%s-comp-rev-%s", app.Name, app.Namespace)
}

func createResourceTracker(ctx context.Context, cli client.Client, app *v1beta1.Application, rtName string, rtType v1beta1.ResourceTrackerType) (*v1beta1.ResourceTracker, error) {
	rt := &v1beta1.ResourceTracker{}
	rt.SetName(rtName)
	meta.AddFinalizer(rt, Finalizer)
	meta.AddLabels(rt, map[string]string{
		oam.LabelAppName:      app.Name,
		oam.LabelAppNamespace: app.Namespace,
		oam.LabelAppUID:       string(app.UID),
	})
	if app.Status.LatestRevision != nil {
		meta.AddLabels(rt, map[string]string{oam.LabelAppRevision: app.Status.LatestRevision.Name})
	}
	rt.Spec.Type = rtType
	if rtType == v1beta1.ResourceTrackerTypeVersioned {
		rt.Spec.ApplicationGeneration = app.GetGeneration()
		if publishVersion := getPublishVersion(app); publishVersion != "" {
			meta.AddAnnotations(rt, map[string]string{oam.AnnotationPublishVersion: publishVersion})
		}
	} else {
		rt.Spec.ApplicationGeneration = 0
	}
	if utilfeature.DefaultMutableFeatureGate.Enabled(features.GzipResourceTracker) {
		rt.Spec.Compression.Type = compression.Gzip
	}
	// zstd compressor will have higher priority when both gzip and zstd are enabled.
	if utilfeature.DefaultMutableFeatureGate.Enabled(features.ZstdResourceTracker) {
		rt.Spec.Compression.Type = compression.Zstd
	}
	sharding.PropagateScheduledShardIDLabel(app, rt)
	if err := cli.Create(ctx, rt); err != nil {
		return nil, err
	}
	if err := CheckDecoded(rt); err != nil {
		return nil, err
	}
	return rt, nil
}

// CreateRootResourceTracker create root resourcetracker for application
func CreateRootResourceTracker(ctx context.Context, cli client.Client, app *v1beta1.Application) (*v1beta1.ResourceTracker, error) {
	return createResourceTracker(ctx, cli, app, getRootResourceTrackerName(app), v1beta1.ResourceTrackerTypeRoot)
}

// CreateCurrentResourceTracker create versioned resourcetracker for the latest generation of application
func CreateCurrentResourceTracker(ctx context.Context, cli client.Client, app *v1beta1.Application) (*v1beta1.ResourceTracker, error) {
	if publishVersion := getPublishVersion(app); publishVersion != "" {
		return createResourceTracker(ctx, cli, app, fmt.Sprintf("%s-%s-%s", app.Name, publishVersion, app.Namespace), v1beta1.ResourceTrackerTypeVersioned)
	}
	return createResourceTracker(ctx, cli, app, getCurrentResourceTrackerName(app), v1beta1.ResourceTrackerTypeVersioned)
}

// CreateComponentRevisionResourceTracker create resourcetracker to record all component revision for application
func CreateComponentRevisionResourceTracker(ctx context.Context, cli client.Client, app *v1beta1.Application) (*v1beta1.ResourceTracker, error) {
	return createResourceTracker(ctx, cli, app, getComponentRevisionResourceTrackerName(app), v1beta1.ResourceTrackerTypeComponentRevision)
}

func newResourceTrackerFromApplicationResourceTracker(appRt *unstructured.Unstructured) (*v1beta1.ResourceTracker, error) {
	rt := &v1beta1.ResourceTracker{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(appRt.Object, rt); err != nil {
		return nil, err
	}
	namespace := metav1.NamespaceDefault
	if ns := appRt.GetNamespace(); ns != "" {
		namespace = ns
	}
	rt.SetName(appRt.GetName() + "-" + namespace)
	rt.SetNamespace("")
	rt.SetGroupVersionKind(v1beta1.ResourceTrackerKindVersionKind)
	return rt, nil
}

func listApplicationResourceTrackers(ctx context.Context, cli client.Client, app *v1beta1.Application) ([]v1beta1.ResourceTracker, error) {
	rts := v1beta1.ResourceTrackerList{}
	var err error
	if cache.OptimizeListOp {
		err = cli.List(ctx, &rts, client.MatchingFields{cache.AppIndex: app.Namespace + "/" + app.Name})
	} else {
		err = cli.List(ctx, &rts, client.MatchingLabels{
			oam.LabelAppName:      app.Name,
			oam.LabelAppNamespace: app.Namespace,
		})
	}
	if err == nil {
		return rts.Items, nil
	}
	rtError := err
	if !kerrors.IsForbidden(err) && !kerrors.IsUnauthorized(err) {
		return nil, errors.WithMessage(err, "failed to list ResourceTrackers")
	}
	appRts := &unstructured.UnstructuredList{}
	appRts.SetGroupVersionKind(applicationResourceTrackerGroupVersionKind)
	if err = cli.List(ctx, appRts, client.MatchingLabels{
		oam.LabelAppName: app.Name,
	}, client.InNamespace(app.Namespace)); err != nil {
		if velaerrors.IsCRDNotExists(err) {
			return nil, errors.Wrapf(rtError, "no permission for ResourceTracker and vela-prism is not serving ApplicationResourceTracker")
		}
		return nil, err
	}
	var rtArr []v1beta1.ResourceTracker
	for _, appRt := range appRts.Items {
		rt, err := newResourceTrackerFromApplicationResourceTracker(appRt.DeepCopy())
		if err != nil {
			return nil, err
		}
		rtArr = append(rtArr, *rt)
	}
	return rtArr, nil
}

// ListApplicationResourceTrackers list resource trackers for application with all historyRTs sorted by version number
// rootRT -> The ResourceTracker that records life-long resources. These resources will only be recycled when application is removed.
// currentRT -> The ResourceTracker that tracks the resources used by the latest version of application.
// historyRTs -> The ResourceTrackers that tracks the resources in outdated versions.
// crRT -> The ResourceTracker that tracks the component revisions created by the application.
func ListApplicationResourceTrackers(ctx context.Context, cli client.Client, app *v1beta1.Application) (rootRT *v1beta1.ResourceTracker, currentRT *v1beta1.ResourceTracker, historyRTs []*v1beta1.ResourceTracker, crRT *v1beta1.ResourceTracker, err error) {
	metrics.ListResourceTrackerCounter.WithLabelValues("application").Inc()
	rts, err := listApplicationResourceTrackers(ctx, cli, app)
	if err != nil {
		return nil, nil, nil, nil, errors.WithMessage(err, "failed to list ResourceTrackers")
	}
	for _, _rt := range rts {
		rt := _rt.DeepCopy()
		if rt.GetLabels() != nil && rt.GetLabels()[oam.LabelAppUID] != "" && rt.GetLabels()[oam.LabelAppUID] != string(app.UID) {
			return nil, nil, nil, nil, fmt.Errorf("resourcetracker %s exists but controlled by another application (uid: %s), this could probably be cased by some mistakes while garbage collecting outdated resource. Please check this resourcetrakcer and delete it manually", rt.Name, rt.GetLabels()[oam.LabelAppUID])
		}
		// Taken as is, a tracker whose compressed resources could not be decoded would look like
		// one that manages nothing, and garbage collection would act on that.
		if err := CheckDecoded(rt); err != nil {
			return nil, nil, nil, nil, err
		}
		switch rt.Spec.Type {
		case v1beta1.ResourceTrackerTypeRoot:
			rootRT = rt
		case v1beta1.ResourceTrackerTypeVersioned:
			if publishVersion := getPublishVersion(app); publishVersion != "" {
				if getPublishVersion(rt) == publishVersion {
					currentRT = rt
				} else {
					historyRTs = append(historyRTs, rt)
				}
			} else {
				if rt.Spec.ApplicationGeneration == app.GetGeneration() {
					currentRT = rt
				} else {
					historyRTs = append(historyRTs, rt)
				}
			}
		case v1beta1.ResourceTrackerTypeComponentRevision:
			crRT = rt
		}
	}
	historyRTs = SortResourceTrackersByVersion(historyRTs, false)
	if currentRT != nil && len(historyRTs) > 0 && currentRT.Spec.ApplicationGeneration < historyRTs[len(historyRTs)-1].Spec.ApplicationGeneration {
		return nil, nil, nil, nil, fmt.Errorf("current publish version %s(gen-%d) is in-use and outdated, found newer gen-%d", getPublishVersion(app), currentRT.Spec.ApplicationGeneration, historyRTs[len(historyRTs)-1].Spec.ApplicationGeneration)
	}
	return rootRT, currentRT, historyRTs, crRT, nil
}

// RecordManifestsInResourceTracker records resources in ResourceTracker
func RecordManifestsInResourceTracker(
	ctx context.Context,
	cli client.Client,
	rt *v1beta1.ResourceTracker,
	manifests []*unstructured.Unstructured,
	metaOnly bool,
	skipGC bool,
	creator string) error {
	if len(manifests) == 0 {
		return nil
	}
	// AddManagedResource replaces records rather than changing them in place, so a copy of the
	// list is enough to undo it.
	before := slices.Clone(rt.Spec.ManagedResources)
	updated := false
	for _, manifest := range manifests {
		updated = rt.AddManagedResource(manifest, metaOnly, skipGC, creator) || updated
	}
	if !updated {
		return nil // nothing recorded changed, so the tracker does not need writing
	}
	return updateOrRestore(ctx, cli, rt, before)
}

// DeletedManifestInResourceTracker marks resources as deleted in resourcetracker, if remove is true, resources will be removed from resourcetracker
func DeletedManifestInResourceTracker(ctx context.Context, cli client.Client, rt *v1beta1.ResourceTracker, manifest *unstructured.Unstructured, remove bool) error {
	// DeleteManagedResource removes a record in place (append over the list), so the copy is
	// taken first.
	before := slices.Clone(rt.Spec.ManagedResources)
	if updated := rt.DeleteManagedResource(manifest, remove); !updated {
		return nil
	}
	return updateOrRestore(ctx, cli, rt, before)
}

// updateOrRestore writes rt as Update does, and when nothing was written (the tracker is
// refused before the write, or the API server fails it) puts back the records it held before
// the change, so the tracker in memory still matches the stored one: garbage collection must
// not see records the API server does not hold, and a retry must still see a deletion it has
// to write.
func updateOrRestore(ctx context.Context, cli client.Client, rt *v1beta1.ResourceTracker, before []v1beta1.ManagedResource) error {
	if err := checkWritable(rt); err != nil {
		rt.Spec.ManagedResources = before
		return err
	}
	if err := cli.Update(ctx, rt); err != nil {
		rt.Spec.ManagedResources = before
		return err
	}
	return CheckDecoded(rt)
}

// checkWritable refuses a tracker that may not be written: one read as undecodable
// (CheckDecoded), and one CheckRecordable refuses. An undecodable tracker reads as one that
// records nothing and is written back with the records it was read with, so writing it would
// drop any change to its records, and a change to its metadata (its finalizer removed) would have
// the API server delete it, leaving what it records untracked.
func checkWritable(rt *v1beta1.ResourceTracker) error {
	if err := CheckDecoded(rt); err != nil {
		return err
	}
	return CheckRecordable(rt)
}

// MaxDecompressedSpecBytesFlag is the vela-core flag that sets the ceiling
// (v1beta1.MaxDecompressedSpecBytes) the compressed records of a tracker or the compressed spec of
// an ApplicationRevision may decode to.
const MaxDecompressedSpecBytesFlag = "--max-decompressed-spec-bytes"

// CheckRecordable refuses a compressed tracker whose records, as the plain JSON its compressed
// form holds, are more than v1beta1.MaxDecompressedSpecBytes(). The API server would store it
// (it caps only the compressed object), but it would read back, there and in every informer, as a
// tracker that records nothing, and garbage collection acting on that deletes what it records. An
// uncompressed tracker is not decoded through the ceiling, so it is not checked. The check
// marshals the records once more than the write does.
func CheckRecordable(rt *v1beta1.ResourceTracker) error {
	if rt.Spec.Compression.Type == compression.Uncompressed || rt.Spec.UndecodedReason != "" {
		return nil
	}
	plain, err := json.Marshal(rt.Spec.ManagedResources)
	if err != nil {
		return fmt.Errorf("cannot encode the records of ResourceTracker %s: %w", rt.Name, err)
	}
	limit := v1beta1.MaxDecompressedSpecBytes()
	if size := int64(len(plain)); size > limit {
		return &RecordRefusedError{Tracker: rt.Name, Size: size, Records: len(rt.Spec.ManagedResources), Limit: limit}
	}
	return nil
}

// RecordRefusedError is CheckRecordable's refusal: the tracker would decode to Size bytes of
// Records records, more than the Limit a tracker may decode to.
type RecordRefusedError struct {
	Tracker string
	Size    int64
	Records int
	Limit   int64
}

func (e *RecordRefusedError) Error() string {
	return fmt.Sprintf("ResourceTracker %s would record %d bytes of resources (%d of them), more than the %d bytes "+
		"a tracker may decode to, so it is not written and the resources are not dispatched; raise vela-core's %s "+
		"above %d, or split the Application", e.Tracker, e.Size, e.Records, e.Limit, MaxDecompressedSpecBytesFlag, e.Size)
}

// NoteRecordRefused notes refusal on rt (oam.AnnotationRecordRefused) with a merge patch of the
// annotation alone, so the garbage collection of a failed run, in this reconcile and the ones
// after it, knows rt does not record all its generation dispatched. The note is set in memory even
// when the patch fails, which covers the collection in the same reconcile; the patch error is
// returned, as is a response that cannot be decoded. The reconciles after a failed patch load rt
// without the note, so the owner keeps the refusal with its run's state as well
// (resourcekeeper.WithRecordRefused). It is never removed: it lives as long as the tracker, which
// is its generation's.
func NoteRecordRefused(ctx context.Context, cli client.Client, rt *v1beta1.ResourceTracker, refusal *RecordRefusedError) error {
	if _, noted := rt.GetAnnotations()[oam.AnnotationRecordRefused]; noted {
		return nil
	}
	base := rt.DeepCopy()
	value := fmt.Sprintf("ResourceTracker %s would have recorded %d bytes, more than the %d bytes a tracker may decode to",
		refusal.Tracker, refusal.Size, refusal.Limit)
	metav1.SetMetaDataAnnotation(&rt.ObjectMeta, oam.AnnotationRecordRefused, value)
	patched := rt.DeepCopy()
	if err := cli.Patch(ctx, patched, client.MergeFrom(base)); err != nil {
		return err
	}
	if err := CheckDecoded(patched); err != nil {
		return err
	}
	patched.DeepCopyInto(rt)
	return nil
}

// CheckDecoded fails for a tracker whose compressed records could not be decoded when it was
// read (including the API server's response to a write, which a client decodes into the object
// it wrote). Such a tracker reads as one that records nothing, and nothing may act on that.
func CheckDecoded(rt *v1beta1.ResourceTracker) error {
	err := rt.Spec.DecodeError()
	if err == nil {
		return nil
	}
	return fmt.Errorf("ResourceTracker %s: %w. The Application is not reconciled until it is dealt with: %s. "+
		"Do not delete the tracker: that leaves the resources it records untracked, so deleting the Application "+
		"later leaves them behind", rt.Name, err, DecodeRemedy(err))
}

// DecodeRemedy says how to get past the DecodeError of a tracker or an ApplicationRevision.
func DecodeRemedy(err error) string {
	if errors.Is(err, v1beta1.ErrDecompressedSpecTooLarge) {
		return fmt.Sprintf("raise vela-core's %s (chart value compressedSpec.maxDecompressedBytes) above its decoded "+
			"size, and it is read again", MaxDecompressedSpecBytesFlag)
	}
	return "restore its spec.compression from a backup"
}

// Update writes rt with cli.Update. It refuses first, writing nothing, a tracker read as
// undecodable or one CheckRecordable refuses (checkWritable), and fails when the API server's
// response, decoded into rt, cannot be decoded.
func Update(ctx context.Context, cli client.Client, rt *v1beta1.ResourceTracker) error {
	if err := checkWritable(rt); err != nil {
		return err
	}
	if err := cli.Update(ctx, rt); err != nil {
		return err
	}
	return CheckDecoded(rt)
}
