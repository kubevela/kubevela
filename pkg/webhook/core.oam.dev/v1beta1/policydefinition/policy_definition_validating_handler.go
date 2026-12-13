/*
 Copyright 2021. The KubeVela Authors.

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

package policydefinition

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"

	"cuelang.org/go/cue"
	admissionv1 "k8s.io/api/admission/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	commonconfig "github.com/oam-dev/kubevela/pkg/controller/common"
	applicationcontroller "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/application"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
	"github.com/oam-dev/kubevela/pkg/definition/nsrestrict"
	"github.com/oam-dev/kubevela/pkg/logging"
	"github.com/oam-dev/kubevela/pkg/oam"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

var policyDefGVR = v1beta1.PolicyDefinitionGVR

// ValidatingHandler handles validation of policy definition
type ValidatingHandler struct {
	// Decoder decodes object
	Decoder admission.Decoder
	Client  client.Client
}

var _ admission.Handler = &ValidatingHandler{}

// Handle validate component definition
//
//nolint:gocyclo // a flat sequence of independent admission checks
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
	logger := logging.NewHandlerLogger(ctx, req, "PolicyDefinitionValidator")

	logger.WithStep("start").Debug("Starting admission validation for PolicyDefinition resource", "operation", req.Operation, "resourceVersion", req.Kind.Version)

	obj := &v1beta1.PolicyDefinition{}
	if req.Resource.String() != policyDefGVR.String() {
		err := fmt.Errorf("expect resource to be %s", policyDefGVR)
		logger.WithStep("resource-check").WithError(err).Error(err, "Admission request targets unexpected resource type - rejecting request",
			"expected", policyDefGVR.String(),
			"actual", req.Resource.String(),
			"operation", req.Operation)
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("%s (requestUID=%s)", err.Error(), req.UID))
	}

	if req.Operation == admissionv1.Create || req.Operation == admissionv1.Update {
		var cueWarnings []string
		if err := h.Decoder.Decode(req, obj); err != nil {
			logger.WithStep("decode").WithError(err).Error(err, "Unable to decode admission request payload into PolicyDefinition object - malformed request")
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("%s (requestUID=%s)", err.Error(), req.UID))
		}
		if obj.Spec.Version != "" {
			logger = logger.WithValues("version", obj.Spec.Version)
		}
		// A metadata-only update (keep.sh and GitOps relabel every built-in
		// definition) leaves the template as it was evaluated when it was
		// admitted, so the template is not evaluated again: not in the child,
		// which would cost a spawn each, and not in-process, where a template
		// stored without the guard (before it existed, or with it off) would
		// run unbounded. The checks that read metadata still run.
		specUnchanged := false
		var old *v1beta1.PolicyDefinition
		if req.Operation == admissionv1.Update {
			stored := &v1beta1.PolicyDefinition{}
			if err := h.Decoder.DecodeRaw(req.OldObject, stored); err == nil {
				old = stored
				specUnchanged = apiequality.Semantic.DeepEqual(old.Spec, obj.Spec)
			}
		}
		// Removing the addon marker takes away the exemption from the output-resource
		// check, so that metadata change runs it; it only parses the template.
		if specUnchanged && obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil {
			if err := webhookutils.CheckOutputResourcesOnAddonMarkerRemoval(old, obj, obj.Spec.Schematic.CUE.Template, upgrade.PolicyKind, h.Client.RESTMapper()); err != nil {
				logger.WithStep("validate-output-resources").WithError(err).Error(err, "CUE template references output resources that don't exist in cluster - unknown resource types detected")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}
		// Render picks a policy up only by its exact scope; a misspelled one would never render.
		if obj.Spec.Scope != v1beta1.DefaultScope && obj.Spec.Scope != v1beta1.ApplicationScope {
			return admission.Denied(fmt.Sprintf("unknown scope %q: a PolicyDefinition's scope is empty or %q (requestUID=%s)",
				obj.Spec.Scope, v1beta1.ApplicationScope, req.UID))
		}
		// A global outside vela-system cannot be created or made global, but one that already is
		// stays editable while it does not apply.
		var namespaceGlobalWarnings []string
		if obj.Spec.Global && obj.Namespace != oam.SystemDefinitionNamespace && !commonconfig.AllowNamespaceGlobalPolicies {
			if !h.wasGlobal(req) {
				return admission.Denied(fmt.Sprintf("global policy %s/%s must be in the %s namespace: global policies apply platform-wide "+
					"(requestUID=%s)", obj.Namespace, obj.Name, oam.SystemDefinitionNamespace, req.UID))
			}
			namespaceGlobalWarnings = append(namespaceGlobalWarnings, fmt.Sprintf("global policy %s/%s does not apply: global policies "+
				"apply only from the %s namespace unless the controller runs with --allow-namespace-global-policies",
				obj.Namespace, obj.Name, oam.SystemDefinitionNamespace))
		}
		logger.WithStep("decode").Debug("Successfully decoded PolicyDefinition from admission request",
			"definitionName", obj.Name,
			"namespace", obj.Namespace,
			"hasSchematic", obj.Spec.Schematic != nil,
			"version", obj.Spec.Version)

		// Compiled once here, and reused below by ValidatePolicyDefinition rather
		// than each check recompiling the same template. cueVal stays the zero
		// Value when there is no schematic to compile; ValidatePolicyDefinition
		// rejects that case before it would ever look at it.
		var cueTemplate string
		var cueVal cue.Value
		if obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil && !specUnchanged {
			logger.WithStep("validate-cue").Debug("Validating CUE template syntax and semantics for PolicyDefinition schematic")

			// Validate against the effective template; with auto-upgrade is enabled
			cueTemplate = obj.Spec.Schematic.CUE.Template
			if *upgrade.EnableCUEVersionCompatibility {
				upgraded, wasUpgraded := upgrade.EnsureCueVersionCompatibility(cueTemplate, obj.Name, upgrade.PolicyKind, upgrade.TemplateAreaMain)
				if wasUpgraded {
					cueWarnings = append(cueWarnings, "CUE template uses legacy syntax that will be auto-upgraded at render time. Run `vela def compat definitions` to scan all definitions for legacy syntax.")
					cueTemplate = upgraded
				}
			}

			if err := webhookutils.GuardPolicyTemplate(ctx, obj.Spec.Scope, obj.Namespace, cueTemplate); err != nil {
				logger.WithStep("validate-cue").WithError(err).Error(err, "CUE template refused by the admission guard")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
			var err error
			cueVal, err = webhookutils.CompilePolicyTemplate(ctx, obj.Spec.Scope, obj.Namespace, cueTemplate)
			if err != nil {
				logger.WithStep("validate-cue").WithError(err).Error(err, "CUE template contains syntax errors or invalid constructs - template compilation failed")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
			if err := webhookutils.ValidateCompiledCuexTemplate(cueVal); err != nil {
				logger.WithStep("validate-cue").WithError(err).Error(err, "CUE template contains syntax errors or invalid constructs - template compilation failed")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
			if err := webhookutils.ValidateOutputResourcesExist(cueTemplate, h.Client.RESTMapper(), obj); err != nil {
				logger.WithStep("validate-output-resources").WithError(err).Error(err, "CUE template references output resources that don't exist in cluster - unknown resource types detected")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
			logger.WithStep("validate-cue").WithSuccess(true).Debug("CUE template validation completed successfully - template is syntactically correct and all output resources exist")
		}

		if obj.Spec.Version != "" {
			if err := webhookutils.ValidateSemanticVersion(obj.Spec.Version); err != nil {
				logger.WithStep("validate-version").WithError(err).Error(err, "PolicyDefinition version does not follow semantic versioning format (x.y.z)", "version", obj.Spec.Version, "expectedFormat", "x.y.z")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
			logger.WithStep("validate-version").Debug("PolicyDefinition version follows semantic versioning format", "version", obj.Spec.Version)
		}

		// Validate identity fields: crate and apiVersion are set together or not at all.
		if resp, denied := webhookutils.DenyOnInvalidIdentity(logger, "PolicyDefinition", obj, obj.Spec.Crate, obj.Spec.APIVersion, req.UID); denied {
			return resp
		}
		if resp, denied := webhookutils.DenyOnInvalidReplaces(ctx, logger, h.Client, obj, velatypes.TypePolicy, req.UID); denied {
			return resp
		}

		// Validate namespace restrictions. A malformed glob would otherwise deny
		// silently at render time, far from where it was written.
		if err := nsrestrict.ValidateObject(obj); err != nil {
			logger.WithStep("validate-namespace-restrictions").WithError(err).Error(err, "PolicyDefinition namespace restriction is not a valid list of namespace names or globs")
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		revisionName := obj.GetAnnotations()[oam.AnnotationDefinitionRevisionName]
		if len(revisionName) != 0 {
			defRevName := fmt.Sprintf("%s-v%s", obj.Name, revisionName)
			if err := webhookutils.ValidateDefinitionRevision(ctx, h.Client, obj, client.ObjectKey{Namespace: obj.Namespace, Name: defRevName}); err != nil {
				logger.WithStep("validate-revision").WithError(err).Error(err, "PolicyDefinition revision conflicts with existing revision or has invalid format", "revisionName", revisionName, "expectedRevisionName", fmt.Sprintf("%s-v%s", obj.Name, revisionName))
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
			logger.WithStep("validate-revision").Debug("PolicyDefinition revision validation completed - no conflicts detected", "revisionName", revisionName)
		}

		if err := webhookutils.ValidateMultipleDefVersionsNotPresent(obj.Spec.Version, revisionName, obj.Kind); err != nil {
			logger.WithStep("validate-version-conflict").WithError(err).Error(err, "PolicyDefinition has conflicting version specifications - cannot have both spec.version and revision annotation", "specVersion", obj.Spec.Version, "revisionName", revisionName)
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		// These constraints read the spec and evaluate the template: an
		// unchanged spec was judged when it was admitted.
		if specUnchanged {
			if len(namespaceGlobalWarnings) > 0 {
				return admission.ValidationResponse(true, "").WithWarnings(namespaceGlobalWarnings...)
			}
			return admission.ValidationResponse(true, "")
		}

		// Validate Application-scoped policy constraints (global=true rules, scope consistency)
		validationResult := applicationcontroller.ValidatePolicyDefinition(ctx, obj, cueTemplate, cueVal)
		validationResult.Warnings = append(validationResult.Warnings, cueWarnings...)
		validationResult.Warnings = append(validationResult.Warnings, namespaceGlobalWarnings...)
		if !validationResult.IsValid() {
			logger.WithStep("validate-policy-definition").Error(nil, "PolicyDefinition failed Application-scoped policy validation", "errors", validationResult.Errors)
			return admission.Denied(fmt.Sprintf("invalid PolicyDefinition: %v (requestUID=%s)", validationResult.Errors, req.UID))
		}

		logger.WithStep("complete").WithSuccess(true, startTime).Debug("PolicyDefinition admission validation completed successfully - resource is valid and will be admitted", "definitionName", obj.Name, "operation", req.Operation)
		if len(validationResult.Warnings) > 0 {
			return admission.ValidationResponse(true, "").WithWarnings(validationResult.Warnings...)
		}
	} else {
		logger.WithStep("skip-validation").Debug("Skipping PolicyDefinition validation - operation does not require validation", "operation", req.Operation, "reason", "only CREATE and UPDATE operations are validated")
	}
	return admission.ValidationResponse(true, "")
}

// RegisterValidatingHandler will register ComponentDefinition validation to webhook
func RegisterValidatingHandler(mgr manager.Manager) {
	server := mgr.GetWebhookServer()
	server.Register("/validating-core-oam-dev-v1beta1-policydefinitions", &webhook.Admission{Handler: &ValidatingHandler{
		Client:  mgr.GetClient(),
		Decoder: admission.NewDecoder(mgr.GetScheme()),
	}})
}

// wasGlobal reports whether req updates a PolicyDefinition that was already global.
func (h *ValidatingHandler) wasGlobal(req admission.Request) bool {
	if req.Operation != admissionv1.Update || len(req.OldObject.Raw) == 0 {
		return false
	}
	old := &v1beta1.PolicyDefinition{}
	if err := h.Decoder.DecodeRaw(req.OldObject, old); err != nil {
		return false
	}
	return old.Spec.Global
}
