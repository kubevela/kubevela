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

package application

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	ctrlrec "github.com/kubevela/pkg/controller/reconciler"
	"github.com/kubevela/pkg/controller/sharding"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	controller "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	"github.com/oam-dev/kubevela/pkg/logging"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	addonvalidation "github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/application/addon"
	cratevalidation "github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/application/crate"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

var _ admission.Handler = &ValidatingHandler{}

// ValidatingHandler handles application
type ValidatingHandler struct {
	Client client.Client
	// APIReader reads straight from the API server, used for the one Namespace
	// lookup a restriction's label selector needs. The cached client would start a
	// cluster-wide Namespace informer inside an admission request.
	APIReader client.Reader
	// Live is the same idea for definitions, as a full client rather than a
	// Reader: resolving a pinned revision asserts its reader back to a
	// client.Client. It sits behind the cache, not in front of it. Nil falls back
	// to Client.
	Live client.Client
	// Decoder decodes objects
	Decoder admission.Decoder

	addonValidator componentValidator
	crateValidator componentValidator

	// controllerUsername is vela-core's own identity, resolved from the
	// manager's kubeconfig the same way RegisterMutatingHandler resolves
	// skipUsers. ValidateAnnotations trusts crates.oam.dev/install-namespace
	// only from this identity, since it is the addon renderer -- never a
	// user's own Application -- that is meant to set it. Empty when it could
	// not be resolved, in which case nobody is trusted and the annotation is
	// always refused.
	controllerUsername string

	// carried is set on the copy withCarriedDefinitions returns.
	carried bool
}

func simplifyError(err error) error {
	switch e := err.(type) { // nolint
	case *field.Error:
		return fmt.Errorf("field \"%s\": %s error encountered, %s. ", e.Field, e.Type, e.Detail)
	default:
		return err
	}
}

func mergeErrors(errs field.ErrorList) error {
	var s strings.Builder
	for i, err := range errs {
		fmt.Fprintf(&s, "\n  %d) %q: %s.", i+1, err.Field, err.Detail)
	}
	return errors.New(s.String())
}

// Handle validate Application Spec here
func (h *ValidatingHandler) Handle(ctx context.Context, req admission.Request) admission.Response {
	startTime := time.Now()
	ctx = logging.WithRequestID(ctx, string(req.UID))
	// Bounded renders of one user's Applications take turns among themselves,
	// so one tenant sending many holds one place in the evaluator's queue and
	// others wait behind at most one of its renders.
	ctx = subproc.WithRequester(ctx, req.UserInfo.Username)
	logger := logging.NewHandlerLogger(ctx, req, "ApplicationValidator")

	logger.WithStep("start").Debug("Starting admission validation for Application resource", "operation", req.Operation, "applicationName", req.Name, "namespace", req.Namespace)

	// Decode the application
	app := &v1beta1.Application{}
	if err := h.Decoder.Decode(req, app); err != nil {
		logger.WithStep("decode").WithError(err).Error(err, "Unable to decode admission request payload into Application object - malformed request")
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("failed to decode: %w (requestUID=%s)", err, req.UID))
	}

	if req.Namespace != "" {
		app.Namespace = req.Namespace
	}

	logger = logger.WithValues(logging.FieldGeneration, app.Generation)
	ctx = logger.IntoContext(ctx)
	ctx = util.SetNamespaceInCtx(ctx, app.Namespace)

	workflowSteps := 0
	if app.Spec.Workflow != nil {
		workflowSteps = len(app.Spec.Workflow.Steps)
	}

	logger.WithStep("decode").Debug("Successfully decoded Application from admission request",
		"applicationName", app.Name,
		"namespace", app.Namespace,
		"componentCount", len(app.Spec.Components),
		"policyCount", len(app.Spec.Policies),
		"workflowSteps", workflowSteps)

	// A quota may ask to be flagged before it refuses; the warnings ride back on an
	// admitted response.
	var warnings []string

	switch req.Operation {
	case admissionv1.Create:
		logger.WithStep("validate-create").Debug("Validating Application creation - checking components, policies, and workflow configuration")
		allErrs, createWarnings := h.ValidateCreate(ctx, app, req)
		warnings = createWarnings
		if len(allErrs) > 0 {
			mergedErr := mergeErrors(allErrs)
			logger.WithStep("validate-create").WithError(mergedErr).Error(mergedErr, "Application creation validation failed - contains invalid components, policies, or workflow steps", "errorCount", len(allErrs), "applicationName", app.Name)
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("%w (requestUID=%s)", mergedErr, req.UID))
		}
		logger.WithStep("validate-create").WithSuccess(true).Debug("Application creation validation completed successfully - all components, policies, and workflows are valid", "applicationName", app.Name)

	case admissionv1.Update:
		logger.WithStep("validate-update").Debug("Validating Application update - comparing new configuration with existing state")
		oldApp := &v1beta1.Application{}
		if err := h.Decoder.DecodeRaw(req.AdmissionRequest.OldObject, oldApp); err != nil {
			logger.WithStep("decode-old").WithError(err).Error(err, "Unable to decode previous Application state from admission request - cannot validate update")
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("%w (requestUID=%s)", simplifyError(err), req.UID))
		}

		logger = logger.WithValues("oldGeneration", oldApp.Generation)

		switch {
		case app.ObjectMeta.DeletionTimestamp.IsZero():
			allErrs, updateWarnings := h.ValidateUpdate(ctx, app, oldApp, req)
			warnings = updateWarnings
			if len(allErrs) > 0 {
				mergedErr := mergeErrors(allErrs)
				logger.WithStep("validate-update").WithError(mergedErr).Error(mergedErr, "Application update validation failed - new configuration contains invalid changes", "errorCount", len(allErrs), "applicationName", app.Name, "oldGeneration", oldApp.Generation, "newGeneration", app.Generation)
				return admission.Errored(http.StatusBadRequest, fmt.Errorf("%w (requestUID=%s)", mergedErr, req.UID))
			}
			logger.WithStep("validate-update").WithSuccess(true).Debug("Application update validation completed successfully - configuration changes are valid", "applicationName", app.Name, "generationChange", fmt.Sprintf("%d->%d", oldApp.Generation, app.Generation))
		case h.changesTerminatingApp(oldApp, app, req):
			// Not validated, so nothing it runs may change: the content would skip every check
			// above. Its finalizers and owner references still change, so deletion can finish.
			logger.WithStep("validate-update").Info("Refusing a change to a terminating Application", "applicationName", app.Name, "deletionTimestamp", app.DeletionTimestamp)
			return admission.Denied(fmt.Sprintf("application %s/%s is being deleted: its spec, labels and annotations can no longer change; "+
				"to remove a finalizer, patch only metadata.finalizers (requestUID=%s)", app.Namespace, app.Name, req.UID))
		default:
			logger.WithStep("skip-validation").Debug("Skipping Application validation - resource is being deleted and validation is not required", "reason", "deletion-in-progress", "deletionTimestamp", app.DeletionTimestamp)
		}

	case admissionv1.Delete:
		logger.WithStep("skip-validation").Debug("Skipping Application validation - DELETE operations do not require content validation", "reason", "delete-operation-no-validation-needed")

	default:
		logger.WithStep("skip-validation").Debug("Skipping Application validation - operation type is not supported by validator", "operation", req.Operation, "reason", "only CREATE, UPDATE, and DELETE operations are handled")
	}

	logger.WithStep("complete").WithSuccess(true, startTime).Debug("Application admission validation completed successfully - resource will be admitted", "applicationName", req.Name, "operation", req.Operation, "namespace", req.Namespace)
	return admission.ValidationResponse(true, "").WithWarnings(warnings...)
}

// changesTerminatingApp reports whether an update of a terminating Application changes what
// it runs. Which controller handles it is not part of that: the scheduled shard (the mutating
// webhook schedules an unscheduled Application on any update, the one removing its last finalizer
// included), the pause label and the controller-version requirement, either of which a paused or
// pinned Application needs changed before any controller cleans it up. Nor is kubectl's record
// of the last applied object, which `kubectl replace` rewrites, nor the KubeVela version vela-core
// records on it. Nor are the names the mutating webhook gives unnamed workflow steps on every
// update: an Application stored without them would otherwise refuse every update. Nor is
// vela-core's own write while the spec stays the same: removing its finalizer, it updates the
// whole object, which may carry metadata it set during the reconcile.
func (h *ValidatingHandler) changesTerminatingApp(oldApp, app *v1beta1.Application, req admission.Request) bool {
	if h.controllerUsername != "" && req.UserInfo.Username == h.controllerUsername &&
		apiequality.Semantic.DeepEqual(oldApp.Spec, app.Spec) {
		return false
	}
	return changesWhatRuns(withoutRouting(oldApp), withoutRouting(app))
}

// withoutRouting returns app without the metadata that picks which controller reconciles it,
// kubectl's last-applied record and vela-core's version record, and with its workflow steps
// named as the mutating webhook names them.
func withoutRouting(app *v1beta1.Application) *v1beta1.Application {
	app = app.DeepCopy()
	delete(app.Labels, sharding.LabelKubeVelaScheduledShardID)
	delete(app.Labels, ctrlrec.LabelPause)
	delete(app.Annotations, oam.AnnotationControllerRequirement)
	delete(app.Annotations, corev1.LastAppliedConfigAnnotation)
	delete(app.Annotations, oam.AnnotationKubeVelaVersion)
	nameWorkflowSteps(app)
	return app
}

// RegisterValidatingHandler will register application validate handler to the webhook
func RegisterValidatingHandler(mgr manager.Manager, _ controller.Args) {
	server := mgr.GetWebhookServer()
	handler := &ValidatingHandler{
		Client:         mgr.GetClient(),
		APIReader:      mgr.GetAPIReader(),
		Live:           webhookutils.LiveClient(mgr),
		Decoder:        admission.NewDecoder(mgr.GetScheme()),
		addonValidator: addonvalidation.NewValidator(mgr.GetClient()),
		crateValidator: cratevalidation.NewValidator(mgr.GetClient()),
	}
	handler.controllerUsername = resolveControllerUsername(mgr.GetConfig())
	server.Register("/validating-core-oam-dev-v1beta1-applications", &webhook.Admission{Handler: handler})
	referenced := &webhook.Admission{Handler: &ReferencedObjectHandler{app: handler, Decoder: handler.Decoder}}
	server.Register("/validating-core-oam-dev-v1alpha1-workflows", referenced)
	server.Register("/validating-core-oam-dev-v1alpha1-policies", referenced)
}

// resolveControllerUsername resolves vela-core's own identity from the
// manager's kubeconfig, the same way RegisterMutatingHandler resolves
// skipUsers. Returns "" when it could not be resolved, logging a warning
// since ValidateAnnotations then refuses crates.oam.dev/install-namespace
// for everyone, including the addon renderer itself.
func resolveControllerUsername(cfg *rest.Config) string {
	userInfo := utils.GetUserInfoFromConfig(cfg)
	if userInfo == nil {
		klog.Warning("[ApplicationValidatingHandler] could not resolve vela-core's own identity; " +
			"crates.oam.dev/install-namespace will be refused on every Application, including the addon renderer's own")
		return ""
	}
	return userInfo.Username
}
