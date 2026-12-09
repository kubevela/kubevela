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
	"time"

	ctrlrec "github.com/kubevela/pkg/controller/reconciler"
	"github.com/kubevela/pkg/controller/sharding"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/validation/field"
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
)

var _ admission.Handler = &ValidatingHandler{}

// ValidatingHandler handles application
type ValidatingHandler struct {
	Client client.Client
	// Decoder decodes objects
	Decoder admission.Decoder

	// controllerUsername is vela-core's own identity, resolved from the manager's kubeconfig.
	// Empty when it could not be resolved.
	controllerUsername string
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
	s := ""
	for i, err := range errs {
		s += fmt.Sprintf("\n  %d) %q: %s.", i+1, err.Field, err.Detail)
	}
	return errors.New(s)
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

	logger.WithStep("start").Info("Starting admission validation for Application resource", "operation", req.Operation, "applicationName", req.Name, "namespace", req.Namespace)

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

	workflowSteps := 0
	if app.Spec.Workflow != nil {
		workflowSteps = len(app.Spec.Workflow.Steps)
	}

	logger.WithStep("decode").Info("Successfully decoded Application from admission request",
		"applicationName", app.Name,
		"namespace", app.Namespace,
		"componentCount", len(app.Spec.Components),
		"policyCount", len(app.Spec.Policies),
		"workflowSteps", workflowSteps)

	ctx = util.SetNamespaceInCtx(ctx, app.Namespace)

	// Admission warnings for an admitted Application; the checks that make them never refuse.
	var warnings []string
	switch req.Operation {
	case admissionv1.Create:
		logger.WithStep("validate-create").Info("Validating Application creation - checking components, policies, and workflow configuration")
		if allErrs := h.ValidateCreate(ctx, app, req); len(allErrs) > 0 {
			mergedErr := mergeErrors(allErrs)
			logger.WithStep("validate-create").WithError(mergedErr).Error(mergedErr, "Application creation validation failed - contains invalid components, policies, or workflow steps", "errorCount", len(allErrs), "applicationName", app.Name)
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("%w (requestUID=%s)", mergedErr, req.UID))
		}
		warnings = workflowRestartWarnings(app, nil)
		logger.WithStep("validate-create").WithSuccess(true).Info("Application creation validation completed successfully - all components, policies, and workflows are valid", "applicationName", app.Name)

	case admissionv1.Update:
		logger.WithStep("validate-update").Info("Validating Application update - comparing new configuration with existing state")
		oldApp := &v1beta1.Application{}
		if err := h.Decoder.DecodeRaw(req.AdmissionRequest.OldObject, oldApp); err != nil {
			logger.WithStep("decode-old").WithError(err).Error(err, "Unable to decode previous Application state from admission request - cannot validate update")
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("%w (requestUID=%s)", simplifyError(err), req.UID))
		}

		logger = logger.WithValues("oldGeneration", oldApp.Generation)

		switch {
		case app.ObjectMeta.DeletionTimestamp.IsZero():
			if allErrs := h.ValidateUpdate(ctx, app, oldApp, req); len(allErrs) > 0 {
				mergedErr := mergeErrors(allErrs)
				logger.WithStep("validate-update").WithError(mergedErr).Error(mergedErr, "Application update validation failed - new configuration contains invalid changes", "errorCount", len(allErrs), "applicationName", app.Name, "oldGeneration", oldApp.Generation, "newGeneration", app.Generation)
				return admission.Errored(http.StatusBadRequest, fmt.Errorf("%w (requestUID=%s)", mergedErr, req.UID))
			}
			warnings = workflowRestartWarnings(app, oldApp)
			logger.WithStep("validate-update").WithSuccess(true).Info("Application update validation completed successfully - configuration changes are valid", "applicationName", app.Name, "generationChange", fmt.Sprintf("%d->%d", oldApp.Generation, app.Generation))
		case h.changesTerminatingApp(oldApp, app, req):
			// Not validated, so nothing it runs may change: the content would skip every check
			// above. Its finalizers and owner references still change, so deletion can finish.
			logger.WithStep("validate-update").Info("Refusing a change to a terminating Application", "applicationName", app.Name, "deletionTimestamp", app.DeletionTimestamp)
			return admission.Denied(fmt.Sprintf("application %s/%s is being deleted: its spec, labels and annotations can no longer change; "+
				"to remove a finalizer, patch only metadata.finalizers (requestUID=%s)", app.Namespace, app.Name, req.UID))
		default:
			logger.WithStep("skip-validation").Info("Skipping Application validation - resource is being deleted and validation is not required", "reason", "deletion-in-progress", "deletionTimestamp", app.DeletionTimestamp)
		}

	case admissionv1.Delete:
		logger.WithStep("skip-validation").Info("Skipping Application validation - DELETE operations do not require content validation", "reason", "delete-operation-no-validation-needed")

	default:
		logger.WithStep("skip-validation").Info("Skipping Application validation - operation type is not supported by validator", "operation", req.Operation, "reason", "only CREATE, UPDATE, and DELETE operations are handled")
	}

	logger.WithStep("complete").WithSuccess(true, startTime).Info("Application admission validation completed successfully - resource will be admitted", "applicationName", req.Name, "operation", req.Operation, "namespace", req.Namespace)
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
		Client:  mgr.GetClient(),
		Decoder: admission.NewDecoder(mgr.GetScheme()),
	}
	if userInfo := utils.GetUserInfoFromConfig(mgr.GetConfig()); userInfo != nil {
		handler.controllerUsername = userInfo.Username
	}
	server.Register("/validating-core-oam-dev-v1beta1-applications", &webhook.Admission{Handler: handler})
	referenced := &webhook.Admission{Handler: &ReferencedObjectHandler{app: handler, Decoder: handler.Decoder}}
	server.Register("/validating-core-oam-dev-v1alpha1-workflows", referenced)
	server.Register("/validating-core-oam-dev-v1alpha1-policies", referenced)
}
