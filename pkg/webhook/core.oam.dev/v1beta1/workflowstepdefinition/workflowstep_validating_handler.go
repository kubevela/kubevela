/*
Copyright 2024 The KubeVela Authors.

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

// Package workflowstepdefinition provides admission control validation
// for WorkflowStepDefinition resources in KubeVela.
package workflowstepdefinition

import (
	"context"
	"fmt"
	"net/http"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"

	admissionv1 "k8s.io/api/admission/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
	"github.com/oam-dev/kubevela/pkg/definition/nsrestrict"
	"github.com/oam-dev/kubevela/pkg/logging"
	"github.com/oam-dev/kubevela/pkg/oam"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

const (
	// ValidationWebhookPath defines the HTTP path for the validation webhook
	ValidationWebhookPath = "/validating-core-oam-dev-v1beta1-workflowstepdefinitions"
)

var (
	workflowStepDefGVR = v1beta1.WorkflowStepDefinitionGVR
)

// ValidatingHandler handles validation of WorkflowStepDefinition resources.
type ValidatingHandler struct {
	Decoder admission.Decoder
	Client  client.Client
}

// InjectClient injects the Kubernetes client into the handler.
func (h *ValidatingHandler) InjectClient(c client.Client) error {
	h.Client = c
	return nil
}

// InjectDecoder injects the admission decoder into the handler.
func (h *ValidatingHandler) InjectDecoder(d admission.Decoder) error {
	h.Decoder = d
	return nil
}

// Handle validates WorkflowStepDefinition resources during admission control.
func (h *ValidatingHandler) Handle(ctx context.Context, req admission.Request) admission.Response {
	// CUE's parser recurses once per level of nesting, and a deep enough template overflows the
	// stack, which no recover catches: refuse one before anything parses it.
	if req.Object.Raw != nil {
		if err := nesting.CheckJSONStrings(req.Object.Raw, nesting.MaxDepth); err != nil {
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}
	}
	startTime := time.Now()
	ctx = logging.WithRequestID(ctx, string(req.UID))
	logger := logging.NewHandlerLogger(ctx, req, "WorkflowStepDefinitionValidator")

	logger.WithStep("start").Debug("Starting admission validation for WorkflowStepDefinition resource", "operation", req.Operation, "resourceVersion", req.Kind.Version)

	// Validate resource type
	if req.Resource.String() != workflowStepDefGVR.String() {
		err := fmt.Errorf("expected resource to be %s, got %s", workflowStepDefGVR, req.Resource.String())
		logger.WithStep("resource-check").WithError(err).Error(err, "Admission request targets unexpected resource type - rejecting request",
			"expected", workflowStepDefGVR.String(),
			"actual", req.Resource.String(),
			"operation", req.Operation)
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("%s (requestUID=%s)", err.Error(), req.UID))
	}

	// Only validate create and update operations
	if req.Operation != admissionv1.Create && req.Operation != admissionv1.Update {
		logger.WithStep("skip-validation").Debug("Skipping WorkflowStepDefinition validation - operation does not require validation", "operation", req.Operation, "reason", "only CREATE and UPDATE operations are validated")
		return admission.ValidationResponse(true, "Operation does not require validation")
	}

	// Decode the object
	obj := &v1beta1.WorkflowStepDefinition{}
	if err := h.Decoder.Decode(req, obj); err != nil {
		logger.WithStep("decode").WithError(err).Error(err, "Unable to decode admission request payload into WorkflowStepDefinition object - malformed request")
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("failed to decode: %s (requestUID=%s)", err.Error(), req.UID))
	}

	if obj.Spec.Version != "" {
		logger = logger.WithValues("version", obj.Spec.Version)
	}
	logger.WithStep("decode").Debug("Successfully decoded WorkflowStepDefinition from admission request",
		"definitionName", obj.Name,
		"namespace", obj.Namespace,
		"hasSchematic", obj.Spec.Schematic != nil,
		"version", obj.Spec.Version)

	// An update that leaves the spec as it is cannot be refused for a problem the stored
	// definition already has, or a rule added since it was admitted would refuse every later
	// label or annotation change. The checks that read only the spec go through refuse, so with
	// the spec unchanged their failure is the stored definition's and is returned as a warning
	// instead. The crate identity and the revision annotation read the labels and annotations
	// the update itself may change, so they always deny. The restrict-namespaces annotation
	// denies unless the stored definition carries the same value.
	var warnings []string
	specUnchanged := false
	restrictAnnotationUnchanged := false
	if req.Operation == admissionv1.Update {
		stored := &v1beta1.WorkflowStepDefinition{}
		if err := h.Decoder.DecodeRaw(req.OldObject, stored); err == nil {
			specUnchanged = apiequality.Semantic.DeepEqual(obj.Spec, stored.Spec)
			restrictAnnotationUnchanged = obj.Annotations[oam.AnnotationRestrictNamespaces] == stored.Annotations[oam.AnnotationRestrictNamespaces]
		}
	}
	refuse := func(msg string) (admission.Response, bool) {
		if specUnchanged {
			warnings = append(warnings, msg+" (the stored definition already has this problem; fix it before changing the spec)")
			return admission.Response{}, false
		}
		return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", msg, req.UID)), true
	}

	// Validate CUE template and output resources
	if obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil {
		logger.WithStep("validate-cue").Debug("Validating CUE template for WorkflowStepDefinition schematic")

		cueTemplate := obj.Spec.Schematic.CUE.Template
		if *upgrade.EnableCUEVersionCompatibility {
			upgraded, wasUpgraded := upgrade.EnsureCueVersionCompatibility(cueTemplate, obj.Name, upgrade.WorkflowStepKind, upgrade.TemplateAreaMain)
			if wasUpgraded {
				warnings = append(warnings, "CUE template uses legacy syntax that will be auto-upgraded at render time. Run `vela def compat definitions` to scan all definitions for legacy syntax.")
				cueTemplate = upgraded
			}
		}

		// Compile the template that will actually be used at render time, i.e.
		// post-upgrade, so legacy syntax the compat engine already knows how to
		// fix doesn't get rejected here as though it were unfixable.
		// On a spec-unchanged update refuse only warns, and the in-process
		// validation is skipped: it is what the budget guards against. The
		// guard still runs for an unchanged spec, where the other definition
		// handlers skip the template evaluation altogether: here a validation
		// error on an unchanged spec is reported as a warning, and the guard
		// is what keeps a stored template over the budget (stored before the
		// guard existed, or with it off) from being evaluated unbounded. Re-applying the same
		// template spawns nothing once it has passed (subproc remembers it).
		if err := webhookutils.GuardWorkflowStepTemplate(ctx, cueTemplate); err != nil {
			logger.WithStep("validate-cue").WithError(err).Error(err, "CUE template refused by the admission guard")
			if resp, denied := refuse(err.Error()); denied {
				return resp
			}
		} else if err := webhookutils.ValidateWorkflowStepCuexTemplate(ctx, cueTemplate); err != nil {
			logger.WithStep("validate-cue").WithError(err).Error(err, "CUE template contains syntax errors or invalid constructs - template compilation failed")
			if resp, denied := refuse(err.Error()); denied {
				return resp
			}
		}
		logger.WithStep("validate-cue").WithSuccess(true).Debug("CUE template validation completed successfully - template is syntactically correct")

		if err := webhookutils.ValidateOutputResourcesExist(cueTemplate, h.Client.RESTMapper(), obj); err != nil {
			logger.WithStep("validate-cue").WithError(err).Error(err, "CUE template references output resources that don't exist in cluster - unknown resource types detected")
			if resp, denied := refuse("output resource validation failed: " + err.Error()); denied {
				return resp
			}
		}
		logger.WithStep("validate-cue").WithSuccess(true).Debug("CUE template validation completed successfully - all referenced resources exist in cluster")
	}

	// Validate semantic version
	if obj.Spec.Version != "" {
		if err := webhookutils.ValidateSemanticVersion(obj.Spec.Version); err != nil {
			logger.WithStep("validate-version").WithError(err).Error(err, "WorkflowStepDefinition version does not follow semantic versioning format (x.y.z)", "version", obj.Spec.Version, "expectedFormat", "x.y.z")
			if resp, denied := refuse("semantic version validation failed: " + err.Error()); denied {
				return resp
			}
		}
		logger.WithStep("validate-version").Debug("WorkflowStepDefinition version follows semantic versioning format", "version", obj.Spec.Version)
	}

	// Validate identity fields: crate and apiVersion are set together or not at all.
	if resp, denied := webhookutils.DenyOnInvalidIdentity(logger, "WorkflowStepDefinition", obj, obj.Spec.Crate, obj.Spec.APIVersion, req.UID); denied {
		return resp
	}
	if resp, denied := webhookutils.DenyOnInvalidReplaces(ctx, logger, h.Client, obj, velatypes.TypeWorkflowStep, req.UID); denied {
		return resp
	}

	// Validate namespace restrictions. A malformed glob would otherwise deny
	// silently at render time, far from where it was written.
	if err := nsrestrict.ValidateSpec(obj); err != nil {
		logger.WithStep("validate-namespace-restrictions").WithError(err).Error(err, "WorkflowStepDefinition namespace restriction is not a valid list of namespace names or globs")
		if resp, denied := refuse(err.Error()); denied {
			return resp
		}
	}
	if err := nsrestrict.ValidateAnnotation(obj.Annotations); err != nil {
		logger.WithStep("validate-namespace-restrictions").WithError(err).Error(err, "WorkflowStepDefinition namespace restriction annotation is not a valid list of namespace names or globs")
		if !restrictAnnotationUnchanged {
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}
		warnings = append(warnings, err.Error()+" (the stored definition already has this problem; fix it before changing the annotation)")
	}

	// Validate version conflicts
	revisionName := obj.Annotations[oam.AnnotationDefinitionRevisionName]
	if err := webhookutils.ValidateMultipleDefVersionsNotPresent(obj.Spec.Version, revisionName, obj.Kind); err != nil {
		logger.WithStep("validate-version-conflict").WithError(err).Error(err, "WorkflowStepDefinition has conflicting version specifications - cannot have both spec.version and revision annotation", "specVersion", obj.Spec.Version, "revisionName", revisionName)
		return admission.Denied(fmt.Sprintf("definition version conflict: %s (requestUID=%s)", err.Error(), req.UID))
	}

	logger.WithStep("complete").WithSuccess(true, startTime).Debug("WorkflowStepDefinition admission validation completed successfully - resource is valid and will be admitted", "definitionName", obj.Name, "operation", req.Operation)
	if len(warnings) > 0 {
		return admission.ValidationResponse(true, "").WithWarnings(warnings...)
	}
	return admission.ValidationResponse(true, "Validation passed")
}

// RegisterValidatingHandler registers the WorkflowStepDefinition validation webhook with the manager.
func RegisterValidatingHandler(mgr manager.Manager) {
	logger := logging.New()
	logger.Info("Registering WorkflowStepDefinition validation webhook", "path", ValidationWebhookPath)

	server := mgr.GetWebhookServer()
	server.Register(ValidationWebhookPath, &webhook.Admission{
		Handler: &ValidatingHandler{
			Client:  mgr.GetClient(),
			Decoder: admission.NewDecoder(mgr.GetScheme()),
		},
	})
}
