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

package app

import (
	"context"

	"github.com/pkg/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apicommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/application"
	"github.com/oam-dev/kubevela/pkg/controller/utils"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// ErrNotMatchRevision -
var ErrNotMatchRevision = errors.Errorf("failed to find revision matching the application")

// ErrPublishVersionNotChange -
var ErrPublishVersionNotChange = errors.Errorf("the PublishVersion is not changed")

// ErrRevisionNotChange -
var ErrRevisionNotChange = errors.Errorf("the revision is not changed")

// RevisionContextKey if this key is exit in ctx, we should use it preferentially
var RevisionContextKey = "revision-context-key"

// RollbackApplicationWithRevision make the exist application rollback to specified revision.
// revisionCtx the context used to manage the application revision.
func RollbackApplicationWithRevision(ctx context.Context, cli client.Client, appName, appNamespace, revisionName, publishVersion string) (*v1beta1.ApplicationRevision, *v1beta1.Application, error) {
	revisionCtx, ok := ctx.Value(&RevisionContextKey).(context.Context)
	if !ok {
		revisionCtx = ctx
	}
	// check revision
	revs, err := application.GetSortedAppRevisions(revisionCtx, cli, appName, appNamespace)
	if err != nil {
		return nil, nil, err
	}
	var matchedRev *v1beta1.ApplicationRevision
	for _, rev := range revs {
		if rev.Name == revisionName {
			matchedRev = rev.DeepCopy()
		}
	}
	if matchedRev == nil {
		return nil, nil, ErrNotMatchRevision
	}
	// Read as is, a revision whose compressed spec could not be decoded has no components, and
	// rolling back to it would empty the Application and delete everything it runs.
	if err := matchedRev.Spec.DecodeError(); err != nil {
		return nil, nil, errors.Wrapf(err, "cannot roll back to revision %s", revisionName)
	}

	app := &v1beta1.Application{}
	if err := cli.Get(ctx, k8stypes.NamespacedName{Name: appName, Namespace: appNamespace}, app); err != nil {
		return nil, nil, err
	}

	if appPV := oam.GetPublishVersion(app); appPV == publishVersion {
		return nil, nil, ErrPublishVersionNotChange
	}

	if app != nil && app.Status.LatestRevision != nil && app.Status.LatestRevision.Name == revisionName {
		return nil, nil, ErrRevisionNotChange
	}

	// Create the new revision before the app is touched, so a refused or failed
	// create (admission, quota, a name taken meanwhile) leaves the app as it was.
	// It is copied from the matched revision and numbered after every existing
	// revision, so it never collides with one.
	appKey := client.ObjectKeyFromObject(app)
	originalStatus := app.Status.DeepCopy()
	names := make([]string, 0, len(revs))
	for _, rev := range revs {
		names = append(names, rev.Name)
	}
	revName, revisionNum := utils.NextAppRevision(app, names)
	matchedRev.Name = revName
	// A listed object can come back without apiVersion and kind, which the
	// unstructured copy below needs.
	matchedRev.SetGroupVersionKind(v1beta1.ApplicationRevisionGroupVersionKind)
	oam.SetPublishVersion(matchedRev, publishVersion)
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(matchedRev)
	if err != nil {
		return nil, nil, err
	}
	un := &unstructured.Unstructured{Object: obj}
	component.ClearRefObjectForDispatch(un)
	// The copy is the Application's, as the controller writes its revisions: a pinned
	// Application renders only from a revision its UID controls, and the ApplicationRevision
	// webhook admits a user's copy only of a revision the controller made for it.
	owner := metav1.NewControllerRef(app, v1beta1.SchemeGroupVersion.WithKind(v1beta1.ApplicationKind))
	owner.BlockOwnerDeletion = nil
	un.SetOwnerReferences([]metav1.OwnerReference{*owner})
	labels := un.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[oam.LabelAppName] = app.Name
	un.SetLabels(labels)
	if err = cli.Create(revisionCtx, un); err != nil {
		return nil, nil, errors.Wrapf(err, "failed to create new revision %s for application %s", revName, appKey)
	}
	clearRevision := func() {
		if delErr := cli.Delete(revisionCtx, un); delErr != nil {
			klog.Warningf("failed to clear the new revision after failed to rollback application:%s:%s", appName, delErr.Error())
		}
	}

	// freeze the application and switch it to the matched revision's spec
	controllerRequirement, err := FreezeApplication(ctx, cli, app, func() {
		app.Spec = matchedRev.Spec.Application.Spec
		oam.SetPublishVersion(app, publishVersion)
	})
	if err != nil {
		clearRevision()
		return nil, nil, errors.Wrapf(err, "failed to freeze application %s before update", appKey)
	}
	// The spec is not put back if a later step fails. Changing it back bumps the
	// generation again, and controllers before the fix for #7816 then delete the
	// resources of an app without a publishVersion.
	defer func() {
		if unfreezeErr := UnfreezeApplication(ctx, cli, app, nil, controllerRequirement); unfreezeErr != nil {
			klog.Errorf("failed to unfreeze application %s after update:%s", appKey, unfreezeErr.Error())
		}
	}()

	// update application status to point to the new revision
	if err = retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if err = cli.Get(ctx, appKey, app); err != nil {
			return err
		}
		app.Status = apicommon.AppStatus{
			LatestRevision: &apicommon.Revision{Name: revName, Revision: revisionNum, RevisionHash: matchedRev.GetLabels()[oam.LabelAppRevisionHash]},
		}
		return cli.Status().Update(ctx, app)
	}); err != nil {
		clearRevision()
		// The update can report an error after it applied, so put the original
		// status back rather than leave it pointing at the deleted revision.
		if restoreErr := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
			if getErr := cli.Get(ctx, appKey, app); getErr != nil {
				return getErr
			}
			// Only undo our own write: a newer status from someone else stays.
			if app.Status.LatestRevision == nil || app.Status.LatestRevision.Name != revName {
				return nil
			}
			app.Status = *originalStatus
			return cli.Status().Update(ctx, app)
		}); restoreErr != nil {
			klog.Warningf("failed to restore the status of application %s after a failed rollback: %s", appKey, restoreErr.Error())
		}
		return nil, nil, errors.Wrapf(err, "failed to update application %s to use new revision %s", appKey, revName)
	}
	return matchedRev, app, nil
}

// FreezeApplication freeze application to disable the reconciling process for it
func FreezeApplication(ctx context.Context, cli client.Client, app *v1beta1.Application, mutate func()) (string, error) {
	return oam.GetControllerRequirement(app), _updateApplicationWithControllerRequirement(ctx, cli, app, mutate, "Disabled")
}

// UnfreezeApplication unfreeze application to enable the reconciling process for it
func UnfreezeApplication(ctx context.Context, cli client.Client, app *v1beta1.Application, mutate func(), originalControllerRequirement string) error {
	return _updateApplicationWithControllerRequirement(ctx, cli, app, mutate, originalControllerRequirement)
}

func _updateApplicationWithControllerRequirement(ctx context.Context, cli client.Client, app *v1beta1.Application, mutate func(), controllerRequirement string) error {
	appKey := client.ObjectKeyFromObject(app)
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if err := cli.Get(ctx, appKey, app); err != nil {
			return err
		}
		oam.SetControllerRequirement(app, controllerRequirement)
		if mutate != nil {
			mutate()
		}
		return cli.Update(ctx, app)
	})
}
