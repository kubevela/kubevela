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

package componentdefinition

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"

	admissionv1 "k8s.io/api/admission/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/definition/nsrestrict"
	"github.com/oam-dev/kubevela/pkg/logging"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

var componentDefGVR = v1beta1.ComponentDefinitionGVR

// ValidatingHandler handles validation of component definition
type ValidatingHandler struct {
	// Decoder decodes object
	Decoder admission.Decoder
	Client  client.Client
	// Live reads straight from the API server, for resolving a chain against a
	// parent that may have been written moments earlier. Nil falls back to
	// Client, which is what tests supplying a fake want.
	Live client.Client
}

var _ admission.Handler = &ValidatingHandler{}

// Handle validate ComponentDefinition Spec here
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
	logger := logging.NewHandlerLogger(ctx, req, "ComponentDefinitionValidator")

	// Using the logger methods directly will show the correct file location
	logger.WithStep("start").Debug("Starting admission validation for ComponentDefinition resource", "operation", req.Operation, "resourceVersion", req.Kind.Version)

	obj := &v1beta1.ComponentDefinition{}
	// Advisory findings, returned with an accepted definition rather than
	// refusing it. Inheritance produces these: a parameter passed to a parent
	// that does not declare it is almost certainly a typo, but CUE accepts it.
	var warnings []string
	if req.Resource.String() != componentDefGVR.String() {
		err := fmt.Errorf("expect resource to be %s", componentDefGVR)
		logger.WithStep("resource-check").WithError(err).Error(err, "Admission request targets unexpected resource type - rejecting request",
			"expected", componentDefGVR.String(),
			"actual", req.Resource.String(),
			"operation", req.Operation)
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("%s (requestUID=%s)", err.Error(), req.UID))
	}

	if req.Operation == admissionv1.Create || req.Operation == admissionv1.Update {
		var warnings []string
		if err := h.Decoder.Decode(req, obj); err != nil {
			logger.WithStep("decode").WithError(err).Error(err, "Unable to decode admission request payload into ComponentDefinition object - malformed request")
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("%s (requestUID=%s)", err.Error(), req.UID))
		}
		// A terminating definition whose spec did not change is only having its
		// finalizers removed. Skipping validation here lets a child whose parent
		// is already gone finish deleting; otherwise the missing parent would
		// refuse the update and the child would hang. A spec edit on a
		// terminating definition is still validated as usual.
		if obj.DeletionTimestamp != nil {
			old := &v1beta1.ComponentDefinition{}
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
		var old *v1beta1.ComponentDefinition
		if req.Operation == admissionv1.Update {
			stored := &v1beta1.ComponentDefinition{}
			if err := h.Decoder.DecodeRaw(req.OldObject, stored); err == nil {
				old = stored
				specUnchanged = apiequality.Semantic.DeepEqual(old.Spec, obj.Spec) && webhookutils.SameParentSelection(old, obj)
			}
		}

		// Add definition-specific fields to logger
		if obj.Spec.Version != "" {
			logger = logger.WithValues("version", obj.Spec.Version)
		}
		logger.WithStep("decode").Debug("Successfully decoded ComponentDefinition from admission request",
			"definitionName", obj.Name,
			"namespace", obj.Namespace,
			"workloadType", obj.Spec.Workload.Type,
			"hasSchematic", obj.Spec.Schematic != nil)

		// Validate workload
		if err := ValidateWorkload(h.Client.RESTMapper(), obj); err != nil {
			logger.WithStep("validate-workload").WithError(err).Error(err, "ComponentDefinition workload configuration is invalid - type and definition must be consistent")
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}
		logger.WithStep("validate-workload").Debug("ComponentDefinition workload configuration validated successfully", "workloadType", obj.Spec.Workload.Type)

		// Judged outside the block below, which is where everything else about
		// `extends` is checked: with no CUE schematic that block is skipped and a
		// definition that composes nothing would be admitted unexamined.
		if err := webhookutils.ValidateExtendsHasTemplate(
			"ComponentDefinition", obj.Name, obj.Spec.Extends, obj.Spec.Schematic); err != nil {
			logger.WithStep("validate-extends").WithError(err).Error(err, "ComponentDefinition extends another but has no template to call it from")
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		// Evaluated like the template, so skipped with it on a metadata-only
		// update.
		if !specUnchanged {
			if err := webhookutils.ValidateKStatus(ctx, obj.Spec.Status); err != nil {
				logger.WithStep("validate-kstatus").WithError(err).Error(err, "ComponentDefinition health policy has a malformed kstatus block")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}

		// A metadata-only update evaluates no template, but a definition that
		// extends another must still name one that exists: only the ancestors'
		// names are resolved (ComponentAncestorNames compiles nothing, unlike
		// ComponentAncestors), so this costs no evaluation.
		if specUnchanged && obj.Spec.Extends != "" && obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil {
			if err := webhookutils.ReadWithLiveRetry(h.Client, h.Live, func(cli client.Client) error {
				_, e := appfile.ComponentAncestorNames(ctx, cli, obj)
				return e
			}); err != nil {
				logger.WithStep("validate-extends").WithError(err).Error(err, "ComponentDefinition extends a definition that cannot be resolved")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}
		// Removing the addon marker takes away the exemption from the output-resource
		// check, so that metadata change runs it; it only parses the template.
		if specUnchanged && obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil {
			if err := webhookutils.CheckOutputResourcesOnAddonMarkerRemoval(old, obj, obj.Spec.Schematic.CUE.Template, upgrade.ComponentKind, h.Client.RESTMapper()); err != nil {
				logger.WithStep("validate-output-resources").WithError(err).Error(err, "CUE template references output resources that don't exist in cluster - unknown resource types detected")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
		}

		// Validate CUE template
		if obj.Spec.Schematic != nil && obj.Spec.Schematic.CUE != nil && !specUnchanged {
			logger.WithStep("validate-cue").Debug("Validating CUE template syntax and semantics for ComponentDefinition schematic")

			// Validate against the effective template; if auto-upgrade is enabled, rewrite legacy
			// syntax before validation so the template compiles correctly.
			cueTemplate := obj.Spec.Schematic.CUE.Template
			if *upgrade.EnableCUEVersionCompatibility {
				upgraded, wasUpgraded := upgrade.EnsureCueVersionCompatibility(cueTemplate, obj.Name, upgrade.ComponentKind, upgrade.TemplateAreaMain)
				if wasUpgraded {
					warnings = append(warnings, "CUE template uses legacy syntax that will be auto-upgraded at render time. Run `vela def compat definitions` to scan all definitions for legacy syntax.")
					cueTemplate = upgraded
				}
			}

			if err := webhookutils.ValidateFinalPlacement(obj.Name, cueTemplate, inherit.ComponentSurface); err != nil {
				logger.WithStep("validate-final").WithError(err).Error(err, "ComponentDefinition marks +final where it cannot be enforced")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}

			// A definition that extends another is judged against what it
			// extends. Compiling its template alone would always fail: `$super` is
			// declared nowhere in it, by design.
			if obj.Spec.Extends != "" {
				var ancestors []inherit.Level
				err := webhookutils.ReadWithLiveRetry(h.Client, h.Live, func(cli client.Client) error {
					var e error
					ancestors, e = appfile.ComponentAncestors(ctx, cli, obj)
					return e
				})
				if err != nil {
					logger.WithStep("validate-extends").WithError(err).Error(err, "ComponentDefinition extends a definition that cannot be resolved")
					return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
				}
				if err := webhookutils.GuardInheritedTemplate(
					ctx, obj.Name, cueTemplate, ancestors, inherit.ComponentSurface,
					webhookutils.StatusSources(obj.Spec.Status)...); err != nil {
					logger.WithStep("validate-extends").WithError(err).Error(err, "ComponentDefinition template refused by the admission guard")
					return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
				}
				warns, err := webhookutils.ValidateInheritedTemplate(
					ctx, obj.Name, cueTemplate, ancestors, inherit.ComponentSurface,
					webhookutils.StatusSources(obj.Spec.Status)...)
				if err != nil {
					logger.WithStep("validate-extends").WithError(err).Error(err, "ComponentDefinition does not satisfy the contract of the definition it extends")
					return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
				}
				warnings = append(warnings, warns...)
				logger.WithStep("validate-extends").WithSuccess(true).Debug("ComponentDefinition inheritance validated", "extends", obj.Spec.Extends, "chainLength", len(ancestors))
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

		// Validate semantic version
		if obj.Spec.Version != "" {
			if err := webhookutils.ValidateSemanticVersion(obj.Spec.Version); err != nil {
				logger.WithStep("validate-version").WithError(err).Error(err, "ComponentDefinition version does not follow semantic versioning format (x.y.z)", "version", obj.Spec.Version, "expectedFormat", "x.y.z")
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
			logger.WithStep("validate-version").Debug("ComponentDefinition version follows semantic versioning format", "version", obj.Spec.Version)
		}

		// Validate identity fields: crate and apiVersion are set together or not at all.
		if resp, denied := webhookutils.DenyOnInvalidIdentity(logger, "ComponentDefinition", obj, obj.Spec.Crate, obj.Spec.APIVersion, req.UID); denied {
			return resp
		}
		if resp, denied := webhookutils.DenyOnInvalidReplaces(ctx, logger, h.Client, obj, velatypes.TypeComponentDefinition, req.UID); denied {
			return resp
		}

		// Validate namespace restrictions. A malformed glob would otherwise deny
		// silently at render time, far from where it was written.
		if err := nsrestrict.ValidateObject(obj); err != nil {
			logger.WithStep("validate-namespace-restrictions").WithError(err).Error(err, "ComponentDefinition namespace restriction is not a valid list of namespace names or globs")
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		// Validate revision
		revisionName := obj.GetAnnotations()[oam.AnnotationDefinitionRevisionName]
		if len(revisionName) != 0 {
			defRevName := fmt.Sprintf("%s-v%s", obj.Name, revisionName)
			if err := webhookutils.ValidateDefinitionRevision(ctx, h.Client, obj, client.ObjectKey{Namespace: obj.Namespace, Name: defRevName}); err != nil {
				logger.WithStep("validate-revision").WithError(err).Error(err, "ComponentDefinition revision conflicts with existing revision or has invalid format", "revisionName", revisionName, "expectedRevisionName", fmt.Sprintf("%s-v%s", obj.Name, revisionName))
				return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
			}
			logger.WithStep("validate-revision").Debug("ComponentDefinition revision validation completed - no conflicts detected", "revisionName", revisionName)
		}

		// Check version conflicts
		if err := webhookutils.ValidateMultipleDefVersionsNotPresent(obj.Spec.Version, revisionName, obj.Kind); err != nil {
			logger.WithStep("validate-version-conflict").WithError(err).Error(err, "ComponentDefinition has conflicting version specifications - cannot have both spec.version and revision annotation", "specVersion", obj.Spec.Version, "revisionName", revisionName)
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
		}

		// Log successful completion
		logger.WithStep("complete").WithSuccess(true, startTime).Debug("ComponentDefinition admission validation completed successfully - resource is valid and will be admitted", "definitionName", obj.Name, "operation", req.Operation)
		if len(warnings) > 0 {
			return admission.ValidationResponse(true, "").WithWarnings(warnings...)
		}
	} else {
		logger.WithStep("skip-validation").Debug("Skipping ComponentDefinition validation - operation does not require validation", "operation", req.Operation, "reason", "only CREATE and UPDATE operations are validated")
	}
	resp := admission.ValidationResponse(true, "")
	resp.Warnings = warnings
	return resp
}

// RegisterValidatingHandler will register ComponentDefinition validation to webhook
func RegisterValidatingHandler(mgr manager.Manager) {
	server := mgr.GetWebhookServer()
	server.Register("/validating-core-oam-dev-v1beta1-componentdefinitions", &webhook.Admission{Handler: &ValidatingHandler{
		Client:  mgr.GetClient(),
		Live:    webhookutils.LiveClient(mgr),
		Decoder: admission.NewDecoder(mgr.GetScheme()),
	}})
}

// ValidateWorkload validates whether the Workload field is valid
func ValidateWorkload(mapper meta.RESTMapper, cd *v1beta1.ComponentDefinition) error {

	// If the Type and Definition are all empty, it will be rejected, unless this
	// definition extends another: it then renders whatever its parent renders,
	// and saying nothing about the workload means the parent's answer.
	//
	// That only holds for a definition with a template to call the parent from.
	// Without one nothing reaches the parent, so the workload would stay empty
	// and the definition would be admitted describing nothing.
	if cd.Spec.Workload.Type == "" && cd.Spec.Workload.Definition == (common.WorkloadGVK{}) {
		if cd.Spec.Extends != "" {
			if cd.Spec.Schematic == nil || cd.Spec.Schematic.CUE == nil {
				return fmt.Errorf(
					"ComponentDefinition %s extends %s but has no CUE template to call it from; "+
						"add a `%s: properties: {...}` block, or state the workload itself",
					cd.Name, cd.Spec.Extends, inherit.SuperField)
			}
			return nil
		}
		return fmt.Errorf("neither the type nor the definition of the workload field in the ComponentDefinition %s can be empty", cd.Name)
	}

	// An addon's definition may name a kind its own chart has yet to
	// install: one pending, or one its Application's workflow applies. The
	// controller checks the kind once that workflow succeeds.
	if cd.Labels[oam.LabelAddonPending] != "" || appliedByAddonWorkflow(cd.Labels) {
		return nil
	}

	// If Type and Definition don't point to the same workload, it is refused.
	// A kind the hub does not serve is left to the spokes that serve it.
	if cd.Spec.Workload.Type != "" && cd.Spec.Workload.Definition != (common.WorkloadGVK{}) {
		defRef, err := util.ConvertWorkloadGVK2Definition(mapper, cd.Spec.Workload.Definition)
		if meta.IsNoMatchError(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if defRef.Name != cd.Spec.Workload.Type {
			return fmt.Errorf("the type and the definition of the workload field in ComponentDefinition %s should represent the same workload", cd.Name)
		}
	}
	return nil
}

// appliedByAddonWorkflow reports a definition an addon's own Application, in
// the system namespace, applies.
func appliedByAddonWorkflow(labels map[string]string) bool {
	return labels[oam.LabelAppNamespace] == oam.SystemDefinitionNamespace && strings.HasPrefix(labels[oam.LabelAppName], "addon-")
}
