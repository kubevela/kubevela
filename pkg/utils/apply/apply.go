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

package apply

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	"github.com/mitchellh/hashstructure/v2"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/kubeutil"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const (
	// LabelRenderHash is the label that record the hash value of the rendering resource.
	LabelRenderHash = "oam.dev/render-hash"
)

// logDebug equals pkg/controller/common.LogDebug, which this package cannot import:
// it is part of the apply/ResourceTracker library (see pkg/resourcekeeper/boundary_test.go).
const logDebug klog.Level = 1

// Applicator applies new state to an object or create it if not exist.
// It uses the same mechanism as `kubectl apply`, that is, for each resource being applied,
// computing a three-way diff merge in client side based on its current state, modified stated,
// and last-applied-state which is tracked through an specific annotation.
// If the resource doesn't exist before, Apply will create it.
type Applicator interface {
	Apply(context.Context, client.Object, ...ApplyOption) error
}

type applyAction struct {
	takeOver         bool
	readOnly         bool
	isShared         bool
	sharer           string
	writesSharers    bool
	skipUpdate       bool
	updateAnnotation bool
	dryRun           bool
	quiet            bool
	updateStrategy   v1alpha1.ResourceUpdateStrategy
	ignorePaths      []string
}

// ApplyOption is called before applying state to the object.
// ApplyOption is still called even if the object does NOT exist.
// If the object does not exist, `existing` will be assigned as `nil`.
// nolint
type ApplyOption func(act *applyAction, existing, desired client.Object) error

// NewAPIApplicator creates an Applicator that applies state to an
// object or creates the object if not exist.
func NewAPIApplicator(c client.Client) *APIApplicator {
	return &APIApplicator{
		creator: creatorFn(createOrGetExisting),
		patcher: patcherFn(threeWayMergePatch),
		c:       c,
	}
}

type creator interface {
	createOrGetExisting(context.Context, *applyAction, client.Client, client.Object, ...ApplyOption) (client.Object, error)
}

type creatorFn func(context.Context, *applyAction, client.Client, client.Object, ...ApplyOption) (client.Object, error)

func (fn creatorFn) createOrGetExisting(ctx context.Context, act *applyAction, c client.Client, o client.Object, ao ...ApplyOption) (client.Object, error) {
	return fn(ctx, act, c, o, ao...)
}

type patcher interface {
	patch(c, m client.Object, a *applyAction) (client.Patch, error)
}

type patcherFn func(c, m client.Object, a *applyAction) (client.Patch, error)

func (fn patcherFn) patch(c, m client.Object, a *applyAction) (client.Patch, error) {
	return fn(c, m, a)
}

// APIApplicator implements Applicator
type APIApplicator struct {
	creator
	patcher
	c client.Client
}

// loggingApply will record a log with desired object applied
func loggingApply(msg string, desired client.Object, quiet bool) {
	if quiet {
		return
	}
	d, ok := desired.(metav1.Object)
	if !ok {
		klog.V(logDebug).InfoS(msg, "resource", desired.GetObjectKind().GroupVersionKind().String())
		return
	}
	klog.V(logDebug).InfoS(msg, "name", d.GetName(), "resource", desired.GetObjectKind().GroupVersionKind().String())
}

// trimLastAppliedConfigurationForSpecialResources will filter special object that can reduce the record for "app.oam.dev/last-applied-configuration" annotation.
func trimLastAppliedConfigurationForSpecialResources(desired client.Object) bool {
	if desired == nil {
		return false
	}
	// Secrets, ConfigMaps and CRDs can outgrow the 256 KiB annotation limit, so they get no last-applied record.
	switch desired.(type) {
	case *corev1.ConfigMap, *corev1.Secret, *v1.CustomResourceDefinition:
		return false
	}
	gvk := desired.GetObjectKind().GroupVersionKind()
	switch {
	case gvk.Group == "" && (gvk.Kind == "Secret" || gvk.Kind == "ConfigMap"):
		return false
	case gvk.Group == v1.GroupName && gvk.Kind == "CustomResourceDefinition":
		return false
	}
	ann := desired.GetAnnotations()
	if ann != nil && oam.IsSkipLastAppliedConfig(ann[oam.AnnotationLastAppliedConfig]) {
		return false
	}
	return true
}

func needRecreate(recreateFields []string, existing, desired client.Object) (bool, error) {
	if len(recreateFields) == 0 {
		return false, nil
	}
	_existing, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(existing)
	_desired, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(desired)
	flag := false
	for _, field := range recreateFields {
		ve, err := fieldpath.Pave(_existing).GetValue(field)
		if err != nil {
			return false, fmt.Errorf("unable to get path %s from existing object: %w", field, err)
		}
		vd, err := fieldpath.Pave(_desired).GetValue(field)
		if err != nil {
			return false, fmt.Errorf("unable to get path %s from desired object: %w", field, err)
		}
		if !reflect.DeepEqual(ve, vd) {
			flag = true
		}
	}
	return flag, nil
}

// Apply applies new state to an object or create it if not exist
func (a *APIApplicator) Apply(ctx context.Context, desired client.Object, ao ...ApplyOption) error {
	_, err := generateRenderHash(desired)
	if err != nil {
		return err
	}
	applyAct := &applyAction{updateAnnotation: trimLastAppliedConfigurationForSpecialResources(desired)}
	existing, err := a.createOrGetExisting(ctx, applyAct, a.c, desired, ao...)
	if err != nil {
		return err
	}
	if existing == nil {
		return nil
	}

	// the object already exists, apply new state
	if err := executeApplyOptions(applyAct, existing, desired, ao); err != nil {
		return err
	}

	if applyAct.skipUpdate {
		loggingApply("skip update", desired, applyAct.quiet)
		return nil
	}

	// Short-circuit for shared resources: only patch the shared-by annotation
	// This avoids the three-way merge which could pollute last-applied-configuration
	if applyAct.isShared {
		loggingApply("patching shared resource annotation only", desired, applyAct.quiet)
		return errors.Wrapf(a.addSharer(ctx, existing, desired, applyAct), "cannot patch shared resource annotation")
	}

	strategy := applyAct.updateStrategy
	if strategy.Op == "" {
		if replaceOnUpdate() && isUpdatableResource(desired) {
			strategy.Op = v1alpha1.ResourceUpdateStrategyReplace
		} else {
			strategy.Op = v1alpha1.ResourceUpdateStrategyPatch
		}
	}

	shouldRecreate, err := needRecreate(strategy.RecreateFields, existing, desired)
	if err != nil {
		return fmt.Errorf("failed to evaluate recreateFields: %w", err)
	}
	if shouldRecreate {
		loggingApply("recreating object", desired, applyAct.quiet)
		if applyAct.dryRun { // recreate does not support dryrun
			return nil
		}
		if existing.GetDeletionTimestamp() == nil { // check if recreation needed
			// don't delete a replacement, or drop a sharer joining meanwhile
			preconditions := client.Preconditions{}
			if uid := existing.GetUID(); uid != "" {
				preconditions.UID = &uid
			}
			if rv := existing.GetResourceVersion(); rv != "" && existing.GetAnnotations()[oam.AnnotationAppSharedBy] != "" {
				preconditions.ResourceVersion = &rv
			}
			if err = a.c.Delete(ctx, existing, preconditions); err != nil {
				return errors.Wrap(err, "cannot delete object")
			}
		}
		return errors.Wrap(a.c.Create(ctx, desired), "cannot recreate object")
	}

	switch strategy.Op {
	case v1alpha1.ResourceUpdateStrategyReplace:
		loggingApply("replacing object", desired, applyAct.quiet)
		desired.SetResourceVersion(existing.GetResourceVersion())
		var options []client.UpdateOption
		if applyAct.dryRun {
			options = append(options, client.DryRunAll)
		}
		return errors.Wrapf(a.c.Update(ctx, desired, options...), "cannot update object")
	case v1alpha1.ResourceUpdateStrategyPatch:
		fallthrough
	default:
		loggingApply("patching object", desired, applyAct.quiet)
		patch, err := a.patcher.patch(existing, desired, applyAct)
		if err != nil {
			return errors.Wrap(err, "cannot calculate patch by computing a three way diff")
		}
		if isEmptyPatch(patch) {
			return nil
		}
		if applyAct.writesSharers && !applyAct.dryRun {
			// a conflict fails the reconcile, which recomputes the patch
			if patch, err = withResourceVersion(patch, existing); err != nil {
				return errors.Wrap(err, "cannot make patch conditional on resource version")
			}
		}
		if applyAct.dryRun {
			return errors.Wrapf(a.c.Patch(ctx, desired, patch, client.DryRunAll), "cannot patch object")
		}
		return errors.Wrapf(a.c.Patch(ctx, desired, patch), "cannot patch object")
	}
}

// addSharer adds the sharer to the live list, re-reading it on a conflict.
func (a *APIApplicator) addSharer(ctx context.Context, existing, desired client.Object, act *applyAction) error {
	sharedBy := desired.GetAnnotations()[oam.AnnotationAppSharedBy]
	var patchOpts []client.PatchOption
	if act.dryRun {
		patchOpts = append(patchOpts, client.DryRunAll)
	}
	uid := existing.GetUID()
	// a typed Get clears TypeMeta, so resolve the kind for errors up front
	kind := existing.GetObjectKind().GroupVersionKind().Kind
	if gvk, err := apiutil.GVKForObject(existing, a.c.Scheme()); err == nil {
		kind = gvk.Kind
	}
	refresh := false
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if refresh {
			if err := a.c.Get(ctx, client.ObjectKeyFromObject(existing), existing); err != nil {
				return err
			}
			if uid != "" && existing.GetUID() != uid {
				return fmt.Errorf("%s %s/%s was replaced by another object", kind, existing.GetNamespace(), existing.GetName())
			}
			current := existing.GetAnnotations()[oam.AnnotationAppSharedBy]
			if current == "" {
				return fmt.Errorf("%s %s/%s is no longer shared", kind, existing.GetNamespace(), existing.GetName())
			}
			sharedBy = AddSharer(current, act.sharer)
		}
		refresh = true
		metadata := map[string]interface{}{"annotations": map[string]string{oam.AnnotationAppSharedBy: sharedBy}}
		if rv := existing.GetResourceVersion(); rv != "" {
			metadata["resourceVersion"] = rv
		}
		patch, err := json.Marshal(map[string]interface{}{"metadata": metadata})
		if err != nil {
			return err
		}
		return a.c.Patch(ctx, existing, client.RawPatch(types.MergePatchType, patch), patchOpts...)
	})
}

// ComputeSpecHash computes the hash value of a k8s resource spec
func ComputeSpecHash(spec interface{}) (string, error) {
	// compute a hash value of any resource spec
	specHash, err := hashstructure.Hash(spec, hashstructure.FormatV2, nil)
	if err != nil {
		return "", err
	}
	specHashLabel := strconv.FormatUint(specHash, 16)
	return specHashLabel, nil
}

func generateRenderHash(desired client.Object) (string, error) {
	if desired == nil {
		return "", nil
	}
	desiredHash, err := ComputeSpecHash(desired)
	if err != nil {
		return "", errors.Wrap(err, "compute desired hash")
	}
	kubeutil.AddLabels(desired, map[string]string{
		LabelRenderHash: desiredHash,
	})
	return desiredHash, nil
}

func getRenderHash(existing client.Object) string {
	labels := existing.GetLabels()
	if labels == nil {
		return ""
	}
	return labels[LabelRenderHash]
}

// createOrGetExisting will create the object if it does not exist
// or get and return the existing object
func createOrGetExisting(ctx context.Context, act *applyAction, c client.Client, desired client.Object, ao ...ApplyOption) (client.Object, error) {
	var create = func() (client.Object, error) {
		// execute ApplyOptions even the object doesn't exist
		if err := executeApplyOptions(act, nil, desired, ao); err != nil {
			return nil, err
		}
		if act.readOnly {
			return nil, fmt.Errorf("%s (%s) is marked as read-only but does not exist. You should check the existence of the resource or remove the read-only policy", desired.GetObjectKind().GroupVersionKind().Kind, desired.GetName())
		}
		if act.updateAnnotation {
			if err := addLastAppliedConfigAnnotation(desired); err != nil {
				return nil, err
			}
		}
		loggingApply("creating object", desired, act.quiet)
		if act.dryRun {
			return nil, errors.Wrap(c.Create(ctx, desired, client.DryRunAll), "cannot create object")
		}
		return nil, errors.Wrap(c.Create(ctx, desired), "cannot create object")
	}

	if desired.GetObjectKind().GroupVersionKind().Kind == "" {
		gvk, err := apiutil.GVKForObject(desired, scheme())
		if err == nil {
			desired.GetObjectKind().SetGroupVersionKind(gvk)
		}
	}

	// allow to create object with only generateName
	if desired.GetName() == "" && desired.GetGenerateName() != "" {
		return create()
	}

	existing := &unstructured.Unstructured{}
	existing.GetObjectKind().SetGroupVersionKind(desired.GetObjectKind().GroupVersionKind())
	err := c.Get(ctx, types.NamespacedName{Name: desired.GetName(), Namespace: desired.GetNamespace()}, existing)
	if kerrors.IsNotFound(err) {
		return create()
	}
	if err != nil {
		return nil, errors.Wrap(err, "cannot get object")
	}
	return existing, nil
}

func executeApplyOptions(act *applyAction, existing, desired client.Object, aos []ApplyOption) error {
	// if existing is nil, it means the object is going to be created.
	// ApplyOption function should handle this situation carefully by itself.
	for _, fn := range aos {
		if err := fn(act, existing, desired); err != nil {
			return errors.Wrap(err, "cannot apply ApplyOption")
		}
	}
	return nil
}

// CheckApplyOptions runs options over existing and desired as Apply does, without applying
// anything, and returns the first refusal. An option may set metadata on desired, so pass a
// copy.
func CheckApplyOptions(existing, desired client.Object, options ...ApplyOption) error {
	return executeApplyOptions(&applyAction{}, existing, desired, options)
}

// NotUpdateRenderHashEqual if the render hash of new object equal to the old hash, should not apply.
func NotUpdateRenderHashEqual() ApplyOption {
	return func(act *applyAction, existing, desired client.Object) error {
		if existing == nil || desired == nil || act.isShared {
			return nil
		}
		newSt, ok := desired.(*unstructured.Unstructured)
		if !ok {
			return nil
		}
		oldSt, ok := existing.(*unstructured.Unstructured)
		if !ok {
			return nil
		}
		if getRenderHash(existing) == getRenderHash(desired) {
			*newSt = *oldSt
			act.skipUpdate = true
		}
		return nil
	}
}

// ReadOnly skip apply fo the resource
func ReadOnly() ApplyOption {
	return func(act *applyAction, _, _ client.Object) error {
		act.readOnly = true
		act.skipUpdate = true
		return nil
	}
}

// TakeOver allow take over resources without app owner
func TakeOver() ApplyOption {
	return func(act *applyAction, _, _ client.Object) error {
		act.takeOver = true
		return nil
	}
}

// TakeOverIf is TakeOver for the existing objects the predicate accepts: the caller names
// the shape it may claim and leaves every other unowned object to the refusal. It must run
// before MustBeControlledBy.
func TakeOverIf(accept func(existing client.Object) bool) ApplyOption {
	return func(act *applyAction, existing, _ client.Object) error {
		if existing != nil && accept(existing) {
			act.takeOver = true
		}
		return nil
	}
}

// WithUpdateStrategy set the update strategy for the apply operation
func WithUpdateStrategy(strategy v1alpha1.ResourceUpdateStrategy) ApplyOption {
	return func(act *applyAction, _, _ client.Object) error {
		act.updateStrategy = strategy
		return nil
	}
}

// IgnorePaths excludes the specified field paths (such as "spec.replicas") from updates
// to an existing object. It synchronizes those paths from the freshly fetched existing
// object before hash/diff evaluation and strips non-indexed paths from the generated
// merge patch payload, preventing TOCTOU overwrites against external controllers (e.g. HPA/CronHPA).
func IgnorePaths(paths []string) ApplyOption {
	var filtered []string
	for _, p := range paths {
		if p != "" && p != "*" {
			filtered = append(filtered, p)
		}
	}
	return func(act *applyAction, existing, desired client.Object) error {
		if len(filtered) == 0 {
			return nil
		}
		act.ignorePaths = filtered
		if existing == nil || desired == nil {
			return nil
		}
		if err := syncIgnoredPathsFromExisting(existing, desired, filtered); err != nil {
			return err
		}
		if labels := desired.GetLabels(); labels != nil {
			delete(labels, LabelRenderHash)
			if len(labels) == 0 {
				desired.SetLabels(nil)
			} else {
				desired.SetLabels(labels)
			}
		}
		_, err := generateRenderHash(desired)
		return err
	}
}

func syncIgnoredPathsFromExisting(existing, desired client.Object, paths []string) error {
	existingMap, err := objectToUnstructuredMap(existing)
	if err != nil {
		return err
	}
	desiredUn, desiredIsUnstructured := desired.(*unstructured.Unstructured)
	var desiredMap map[string]interface{}
	if desiredIsUnstructured {
		desiredMap = desiredUn.UnstructuredContent()
	} else {
		desiredMap, err = runtime.DefaultUnstructuredConverter.ToUnstructured(desired)
		if err != nil {
			return err
		}
	}

	existingPaved := fieldpath.Pave(existingMap)
	desiredPaved := fieldpath.Pave(desiredMap)
	for _, path := range paths {
		val, err := existingPaved.GetValue(path)
		if err != nil {
			if fieldpath.IsNotFound(err) {
				if delErr := desiredPaved.DeleteField(path); delErr != nil && !fieldpath.IsNotFound(delErr) {
					return delErr
				}
				continue
			}
			return err
		}
		if err := desiredPaved.SetValue(path, val); err != nil {
			return err
		}
	}
	if !desiredIsUnstructured {
		return runtime.DefaultUnstructuredConverter.FromUnstructured(desiredMap, desired)
	}
	return nil
}

func objectToUnstructuredMap(obj client.Object) (map[string]interface{}, error) {
	if un, ok := obj.(*unstructured.Unstructured); ok {
		return un.DeepCopy().UnstructuredContent(), nil
	}
	return runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
}

// MustBeControllableBy requires that the new object is controllable by an
// object with the supplied UID. An object is controllable if its controller
// reference includes the supplied UID.
func MustBeControllableBy(u types.UID) ApplyOption {
	return func(_ *applyAction, existing, _ client.Object) error {
		if existing == nil {
			return nil
		}
		c := metav1.GetControllerOf(existing.(metav1.Object))
		if c == nil {
			return nil
		}
		if c.UID != u {
			return errors.Errorf("existing object is not controlled by UID %q", u)
		}
		return nil
	}
}

// Owner is whoever may control a resource: its Kind names it in errors, its Key identifies
// it, and ControlledBy reports who controls an object, in that same key format ("" for
// nobody). resourcetracker.Tracked satisfies it.
type Owner interface {
	Kind() string
	Key() string
	ControlledBy(obj client.Object) string
}

// MustBeControlledBy requires that an existing object is controlled by owner. An existing
// object nobody controls is only adopted under take-over.
func MustBeControlledBy(owner Owner) ApplyOption {
	kind, key := owner.Kind(), owner.Key()
	return func(act *applyAction, existing, _ client.Object) error {
		if existing == nil || act.isShared || act.readOnly {
			return nil
		}
		by := controllerOf(existing, owner.ControlledBy)
		// if the existing object has no resource version, it means this resource is an API response not directly from
		// an etcd object but from some external services, such as vela-prism. Then the response does not necessarily
		// contain the owner
		if by == "" && !legacyOwnerValidation() && existing.GetResourceVersion() != "" && !act.takeOver {
			return fmt.Errorf("%s %s/%s exists but not managed by any %s now", existing.GetObjectKind().GroupVersionKind().Kind, existing.GetNamespace(), existing.GetName(), strings.ToLower(kind))
		}
		if by != "" && !sameOwner(by, key) {
			return fmt.Errorf("existing object %s %s/%s is managed by other %s %s", existing.GetObjectKind().GroupVersionKind().Kind, existing.GetNamespace(), existing.GetName(), strings.ToLower(kind), by)
		}
		return nil
	}
}

// MakeCustomApplyOption let user can generate applyOption that restrict change apply action.
func MakeCustomApplyOption(f func(existing, desired client.Object) error) ApplyOption {
	return func(act *applyAction, existing, desired client.Object) error {
		return f(existing, desired)
	}
}

// DisableUpdateAnnotation disable write last config to annotation
func DisableUpdateAnnotation() ApplyOption {
	return func(a *applyAction, existing, _ client.Object) error {
		a.updateAnnotation = false
		return nil
	}
}

// SharedBy lets owner share the resource with whoever else already shares it.
func SharedBy(owner Owner) ApplyOption {
	kind, key := owner.Kind(), owner.Key()
	return func(act *applyAction, existing, desired client.Object) error {
		// Calculate the shared-by annotation value
		var sharedBy string
		if existing != nil && existing.GetAnnotations() != nil {
			sharedBy = existing.GetAnnotations()[oam.AnnotationAppSharedBy]
		}
		sharedBy = AddSharer(sharedBy, key)

		// Always add the shared-by annotation to desired (for create case)
		kubeutil.AddAnnotations(desired, map[string]string{oam.AnnotationAppSharedBy: sharedBy})

		if existing == nil {
			return nil
		}

		// Resource exists - check if controlled by the current owner
		by := controllerOf(existing, owner.ControlledBy)
		if by == "" || sameOwner(key, by) {
			// Owner - use normal three-way merge flow
			act.writesSharers = sharedBy != existing.GetAnnotations()[oam.AnnotationAppSharedBy]
			return nil
		}

		// Resource exists but not controlled by the current owner
		if existing.GetAnnotations() == nil || existing.GetAnnotations()[oam.AnnotationAppSharedBy] == "" {
			// Owner doesn't allow sharing
			return fmt.Errorf("%s is controlled by %s but is not sharable", strings.ToLower(kind), by)
		}

		// Non-owner sharer: set flags for short-circuit in Apply()
		// The short-circuit will only patch the shared-by annotation, avoiding
		// any manipulation of the resource spec or last-applied-configuration
		act.isShared = true
		act.sharer = key
		act.updateAnnotation = false

		return nil
	}
}

// DryRunAll executing all validation, etc without persisting the change to storage.
func DryRunAll() ApplyOption {
	return func(a *applyAction, existing, _ client.Object) error {
		a.dryRun = true
		return nil
	}
}

// Quiet means disable the logger
func Quiet() ApplyOption {
	return func(a *applyAction, existing, _ client.Object) error {
		a.quiet = true
		return nil
	}
}

// isUpdatableResource check whether the resource is updatable
// Resource like v1.Service cannot unset the spec field (the ip spec is filled by service controller)
func isUpdatableResource(desired client.Object) bool {
	// nolint
	switch desired.GetObjectKind().GroupVersionKind() {
	case corev1.SchemeGroupVersion.WithKind("Service"):
		return false
	}
	return true
}
