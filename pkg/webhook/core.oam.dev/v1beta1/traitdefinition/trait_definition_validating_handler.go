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

package traitdefinition

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"

	"github.com/pkg/errors"
	admissionv1 "k8s.io/api/admission/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	controller "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/definition/nsrestrict"
	"github.com/oam-dev/kubevela/pkg/logging"
	"github.com/oam-dev/kubevela/pkg/oam"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

const (
	errValidateDefRef = "error occurs when validating definition reference"

	failInfoDefRefOmitted = "if definition reference is omitted, patch or output with GVK is required"
)

var traitDefGVR = v1beta1.TraitDefinitionGVR

// ValidatingHandler handles validation of trait definition
type ValidatingHandler struct {
	Client client.Client
	// Live reads straight from the API server; see the component handler.
	Live client.Client

	// Decoder decodes object
	Decoder admission.Decoder
	// Validators validate objects
	Validators []TraitDefValidator
}

// TraitDefValidator validate trait definition
type TraitDefValidator interface {
	Validate(context.Context, v1beta1.TraitDefinition) error
}

// TraitDefValidatorFn implements TraitDefValidator
type TraitDefValidatorFn func(context.Context, v1beta1.TraitDefinition) error

// Validate implements TraitDefValidator method
func (fn TraitDefValidatorFn) Validate(ctx context.Context, td v1beta1.TraitDefinition) error {
	return fn(ctx, td)
}

var _ admission.Handler = &ValidatingHandler{}

// Handle validate trait definition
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
	logger := logging.NewHandlerLogger(ctx, req, "TraitDefinitionValidator")

	logger.WithStep("start").Debug("Starting admission validation for TraitDefinition resource", "operation", req.Operation, "resourceVersion", req.Kind.Version)

	obj := &v1beta1.TraitDefinition{}
	// Advisory findings, returned with an accepted definition rather than
	// refusing it.
	var warnings []string
	if req.Resource.String() != traitDefGVR.String() {
		err := fmt.Errorf("expect resource to be %s", traitDefGVR)
		logger.WithStep("resource-check").WithError(err).Error(err, "Admission request targets unexpected resource type - rejecting request",
			"expected", traitDefGVR.String(),
			"actual", req.Resource.String(),
			"operation", req.Operation)
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("%s (requestUID=%s)", err.Error(), req.UID))
	}

	if req.Operation == admissionv1.Create || req.Operation == admissionv1.Update {
		if err := h.Decoder.Decode(req, obj); err != nil {
			logger.WithStep("decode").WithError(err).Error(err, "Unable to decode admission request payload into TraitDefinition object - malformed request")
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("%s (requestUID=%s)", err.Error(), req.UID))
		}
		// A terminating definition whose spec did not change is only having its
		// finalizers removed. Skipping validation here lets a child whose parent
		// is already gone finish deleting; otherwise the missing parent would
		// refuse the update and the child would hang. A spec edit on a
		// terminating definition is still validated as usual.
		if obj.DeletionTimestamp != nil {
			old := &v1beta1.TraitDefinition{}
			if err := h.Decoder.DecodeRaw(req.OldObject, old); err == nil && apiequality.Semantic.DeepEqual(old.Spec, obj.Spec) {
				return admission.Allowed("")
			}
		}
		// A metadata-only update (keep.sh and GitOps relabel every built-in
		// definition) leaves the template as it was evaluated when it was
		// admitted, so the template is not evaluated again: not in the child,
		// which would cost a spawn each, and not in-process, where a template
		// stored without the guard (before it existed, or with it off) would
		// run unbounded. The checks that read metadata still run. A change to
		// app.oam.dev/autoUpdate, which picks the parent revision of an extends
		// chain, counts as a spec change.
		specUnchanged := false
		var old *v1beta1.TraitDefinition
		if req.Operation == admissionv1.Update {
			stored := &v1beta1.TraitDefinition{}
			if err := h.Decoder.DecodeRaw(req.OldObject, stored); err == nil {
				old = stored
				specUnchanged = apiequality.Semantic.DeepEqual(old.Spec, obj.Spec) && webhookutils.SameParentSelection(old, obj)
			}
		}
		if obj.Spec.Version != "" {
			logger = logger.WithValues("version", obj.Spec.Version)
		}
		logger.WithStep("decode").Debug("Successfully decoded TraitDefinition from admission request",
			"definitionName", obj.Name,
			"namespace", obj.Namespace,
			"hasReference", len(obj.Spec.Reference.Name) > 0,
			"hasSchematic", obj.Spec.Schematic != nil)

		for i, validator := range h.Validators {
			if err := validator.Validate(ctx, *obj); err != nil {
				logger.WithStep(fmt.Sprintf("validator-%d", i)).WithError(err).Error(err, "TraitDefinition custom validator failed - definition does not meet validation requirements", "validatorIndex", i)
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}

		if err := ValidateConflictsWith(ctx, *obj); err != nil {
			logger.WithStep("validate-conflicts-with").WithError(err).Error(err, "TraitDefinition conflictsWith contains invalid labelSelector rule")
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		if err := ValidateAppliesToComponents(ctx, *obj); err != nil {
			logger.WithStep("validate-applies-to-components").WithError(err).Error(err, "TraitDefinition appliesToComponents has an entry that is not a definition name")
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		// Judged outside the block below, which is where everything else about
		// `extends` is checked: with no CUE schematic that block is skipped and a
		// definition that composes nothing would be admitted unexamined.
		if err := webhookutils.ValidateExtendsHasTemplate(
			"TraitDefinition", obj.Name, obj.Spec.Extends, obj.Spec.Schematic); err != nil {
			logger.WithStep("validate-extends").WithError(err).Error(err, "TraitDefinition extends another but has no template to call it from")
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		// Evaluated like the template, so skipped with it on a metadata-only
		// update.
		if !specUnchanged {
			if err := webhookutils.ValidateKStatus(ctx, obj.Spec.Status); err != nil {
				logger.WithStep("validate-kstatus").WithError(err).Error(err, "TraitDefinition health policy has a malformed kstatus block")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}

		// validate cueTemplate
		// A metadata-only update evaluates no template, but a definition that
		// extends another must still name one that exists: the chain is only
		// read, never evaluated, so this costs no evaluation.
		if specUnchanged && obj.Spec.Extends != "" && obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil {
			if err := webhookutils.ReadWithLiveRetry(h.Client, h.Live, func(cli client.Client) error {
				_, e := appfile.TraitAncestors(ctx, cli, obj)
				return e
			}); err != nil {
				logger.WithStep("validate-extends").WithError(err).Error(err, "TraitDefinition extends a definition that cannot be resolved")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}
		// Removing the addon marker takes away the exemption from the output-resource
		// check, so that metadata change runs it; it only parses the template.
		if specUnchanged && obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil {
			if err := webhookutils.CheckOutputResourcesOnAddonMarkerRemoval(old, obj, obj.Spec.Schematic.CUE.Template, upgrade.TraitKind, h.Client.RESTMapper()); err != nil {
				logger.WithStep("validate-output-resources").WithError(err).Error(err, "CUE template references output resources that don't exist in cluster - unknown resource types detected")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}

		if obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil && !specUnchanged {
			logger.WithStep("validate-cue").Debug("Validating CUE template syntax and semantics for TraitDefinition schematic")

			// Validate against the effective template; with auto-upgrade is enabled
			cueTemplate := obj.Spec.Schematic.CUE.Template
			if *upgrade.EnableCUEVersionCompatibility {
				upgraded, wasUpgraded := upgrade.EnsureCueVersionCompatibility(cueTemplate, obj.Name, upgrade.TraitKind, upgrade.TemplateAreaMain)
				if wasUpgraded {
					warnings = append(warnings, "CUE template uses legacy syntax that will be auto-upgraded at render time. Run `vela def compat definitions` to scan all definitions for legacy syntax.")
					cueTemplate = upgraded
				}
			}

			if err := webhookutils.ValidateFinalPlacement(obj.Name, cueTemplate, inherit.TraitSurface); err != nil {
				logger.WithStep("validate-final").WithError(err).Error(err, "TraitDefinition marks +final where it cannot be enforced")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}

			// A trait that extends another is judged against what it extends.
			// Compiling its template alone would always fail: `$super` is declared
			// nowhere in it, by design.
			if obj.Spec.Extends != "" {
				var ancestors []inherit.Level
				err := webhookutils.ReadWithLiveRetry(h.Client, h.Live, func(cli client.Client) error {
					var e error
					ancestors, e = appfile.TraitAncestors(ctx, cli, obj)
					return e
				})
				if err != nil {
					logger.WithStep("validate-extends").WithError(err).Error(err, "TraitDefinition extends a definition that cannot be resolved")
					return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
				}
				if err := webhookutils.GuardInheritedTemplate(
					ctx, obj.Name, cueTemplate, ancestors, inherit.TraitSurface,
					webhookutils.StatusSources(obj.Spec.Status)...); err != nil {
					logger.WithStep("validate-extends").WithError(err).Error(err, "TraitDefinition template refused by the admission guard")
					return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
				}
				warns, err := webhookutils.ValidateInheritedTemplate(
					ctx, obj.Name, cueTemplate, ancestors, inherit.TraitSurface,
					webhookutils.StatusSources(obj.Spec.Status)...)
				if err != nil {
					logger.WithStep("validate-extends").WithError(err).Error(err, "TraitDefinition does not satisfy the contract of the definition it extends")
					return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
				}
				warnings = append(warnings, warns...)
				logger.WithStep("validate-extends").WithSuccess(true).Debug("TraitDefinition inheritance validated", "extends", obj.Spec.Extends, "chainLength", len(ancestors))
			} else if err := webhookutils.GuardCuexTemplate(ctx, cueTemplate); err != nil {
				logger.WithStep("validate-cue").WithError(err).Error(err, "CUE template refused by the admission guard")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			} else if err := webhookutils.ValidateCuexTemplate(ctx, cueTemplate); err != nil {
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
				logger.WithStep("validate-version").WithError(err).Error(err, "TraitDefinition version does not follow semantic versioning format (x.y.z)", "version", obj.Spec.Version, "expectedFormat", "x.y.z")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}

		// Validate identity fields: crate and apiVersion are set together or not at all.
		if resp, denied := webhookutils.DenyOnInvalidIdentity(logger, "TraitDefinition", obj, obj.Spec.Crate, obj.Spec.APIVersion, req.UID); denied {
			return resp
		}
		if resp, denied := webhookutils.DenyOnInvalidReplaces(ctx, logger, h.Client, obj, velatypes.TypeTrait, req.UID); denied {
			return resp
		}

		// Validate namespace restrictions. A malformed glob would otherwise deny
		// silently at render time, far from where it was written.
		if err := nsrestrict.ValidateObject(obj); err != nil {
			logger.WithStep("validate-namespace-restrictions").WithError(err).Error(err, "TraitDefinition namespace restriction is not a valid list of namespace names or globs")
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		revisionName := obj.GetAnnotations()[oam.AnnotationDefinitionRevisionName]
		if len(revisionName) != 0 {
			defRevName := fmt.Sprintf("%s-v%s", obj.Name, revisionName)
			if err := webhookutils.ValidateDefinitionRevision(ctx, h.Client, obj, client.ObjectKey{Namespace: obj.Namespace, Name: defRevName}); err != nil {
				logger.WithStep("validate-revision").WithError(err).Error(err, "TraitDefinition revision conflicts with existing revision or has invalid format", "revisionName", revisionName, "expectedRevisionName", fmt.Sprintf("%s-v%s", obj.Name, revisionName))
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}

		version := obj.Spec.Version
		if err := webhookutils.ValidateMultipleDefVersionsNotPresent(version, revisionName, obj.Kind); err != nil {
			logger.WithStep("validate-version-conflict").WithError(err).Error(err, "TraitDefinition has conflicting version specifications - cannot have both spec.version and revision annotation", "specVersion", version, "revisionName", revisionName)
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}
		logger.WithStep("complete").WithSuccess(true, startTime).Debug("TraitDefinition admission validation completed successfully - resource is valid and will be admitted", "definitionName", obj.Name, "operation", req.Operation)
	} else {
		logger.WithStep("skip-validation").Debug("Skipping TraitDefinition validation - operation does not require validation", "operation", req.Operation, "reason", "only CREATE and UPDATE operations are validated")
	}
	resp := admission.ValidationResponse(true, "")
	resp.Warnings = warnings
	return resp
}

// RegisterValidatingHandler will register TraitDefinition validation to webhook
func RegisterValidatingHandler(mgr manager.Manager, _ controller.Args) {
	server := mgr.GetWebhookServer()
	server.Register("/validating-core-oam-dev-v1beta1-traitdefinitions", &webhook.Admission{Handler: &ValidatingHandler{
		Client:  mgr.GetClient(),
		Live:    webhookutils.LiveClient(mgr),
		Decoder: admission.NewDecoder(mgr.GetScheme()),
		Validators: []TraitDefValidator{
			TraitDefValidatorFn(ValidateDefinitionReference),
			// add more validators here
		},
	}})
}

// ValidateConflictsWith validates label selector rules in spec.conflictsWith.
func ValidateConflictsWith(_ context.Context, td v1beta1.TraitDefinition) error {
	for _, rule := range td.Spec.ConflictsWith {
		if !strings.HasPrefix(rule, "labelSelector:") {
			continue
		}
		expr := strings.TrimPrefix(rule, "labelSelector:")
		if strings.TrimSpace(expr) == "" {
			return fmt.Errorf("invalid spec.conflictsWith rule %q: empty label selector", rule)
		}
		if _, err := labels.Parse(expr); err != nil {
			return fmt.Errorf("invalid spec.conflictsWith rule %q: %w", rule, err)
		}
	}
	return nil
}

// ValidateAppliesToComponents checks that each spec.appliesToComponents entry
// names a ComponentDefinition the way a component type does: a definition
// name, or a crate reference <crate>/<line>/<name>. It is the rule a
// definition's replaces list follows. A pinned revision ("webservice@v1") is
// refused rather than ignored: the entry matches every revision anyway, and a
// pin would read as a restriction admission does not apply.
func ValidateAppliesToComponents(_ context.Context, td v1beta1.TraitDefinition) error {
	for _, name := range td.Spec.AppliesToComponents {
		if strings.Contains(name, "@") {
			return fmt.Errorf("invalid spec.appliesToComponents entry %q: list the ComponentDefinition without a revision", name)
		}
		if naming.CheckReplacedName(name) != nil {
			return fmt.Errorf("invalid spec.appliesToComponents entry %q: write a ComponentDefinition name, or <crate>/<line>/<name>", name)
		}
	}
	return nil
}

// ValidateDefinitionReference validates whether the trait definition is valid if
// its `.spec.reference` field is unset.
// It's valid if
// it has at least one output, and all outputs must have GVK
// or it has no output but has a patch
// or it has a patch and outputs, and all outputs must have GVK
// TODO(roywang) currently we only validate whether it contains CUE template.
// Further validation, e.g., output with GVK, valid patch, etc, remains to be done.
func ValidateDefinitionReference(_ context.Context, td v1beta1.TraitDefinition) error {
	if len(td.Spec.Reference.Name) > 0 {
		return nil
	}
	capability, err := appfile.ConvertTemplateJSON2Object(td.Name, td.Spec.Extension, td.Spec.Schematic)
	if err != nil {
		return errors.WithMessage(err, errValidateDefRef)
	}
	if capability.CueTemplate == "" {
		return errors.New(failInfoDefRefOmitted)

	}
	return nil
}
