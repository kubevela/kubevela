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

package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"cuelang.org/go/cue"
	admissionv1 "k8s.io/api/admission/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/accessrules"
	"github.com/oam-dev/kubevela/pkg/auth"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	icontext "github.com/oam-dev/kubevela/pkg/config/context"
	velacue "github.com/oam-dev/kubevela/pkg/cue"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils"
)

var configGVR = configv1alpha1.ConfigGVR

// ValidatingHandler validates Config resources.
type ValidatingHandler struct {
	Decoder admission.Decoder
	Client  client.Client
	// ControllerUser is the controller's own identity. Its writes (an Application's, with the
	// AuthenticateApplication gate off; migration's) have no user behind them to review.
	ControllerUser string
}

var _ admission.Handler = &ValidatingHandler{}

func (h *ValidatingHandler) Handle(ctx context.Context, req admission.Request) admission.Response {
	if req.Resource.String() != configGVR.String() {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("expect resource to be %s", configGVR))
	}
	if req.Operation != admissionv1.Create && req.Operation != admissionv1.Update {
		return admission.ValidationResponse(true, "")
	}

	obj := &configv1alpha1.Config{}
	if err := h.Decoder.Decode(req, obj); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	// spec.templateRef is immutable, matching the legacy factory's ErrChangeTemplate:
	// delete and recreate to move a config to a different template. Compares the whole
	// reference (not just .Name) so a namespace change, or adding/removing the field
	// entirely, is caught too - all three change which template is in effect.
	var oldObj *configv1alpha1.Config
	if req.Operation == admissionv1.Update {
		oldObj = &configv1alpha1.Config{}
		if err := h.Decoder.DecodeRaw(req.OldObject, oldObj); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if !reflect.DeepEqual(obj.Spec.TemplateRef, oldObj.Spec.TemplateRef) {
			return admission.Denied(fmt.Sprintf(
				"%s: delete and recreate the config to use a different template (requestUID=%s)",
				legacyconfig.ErrChangeTemplate, req.UID))
		}
	}

	if obj.Spec.Properties != nil && obj.Spec.PropertiesFrom != nil {
		return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", legacyconfig.ErrMutuallyExclusiveProperties, req.UID))
	}

	asController := h.ControllerUser != "" && req.UserInfo.Username == h.ControllerUser
	if resp := h.checkPropertiesSecretAccess(ctx, req, obj, oldObj, asController); resp != nil {
		return *resp
	}

	if obj.Spec.TemplateRef == nil {
		return admission.ValidationResponse(true, "")
	}

	if resp := h.checkAccessRules(ctx, req, obj, asController); resp != nil {
		return *resp
	}

	creating := req.Operation == admissionv1.Create
	templateNS := legacyconfig.TemplateRefNamespace(obj.Spec.TemplateRef)
	// Who the Config is used from: its own namespace, or for the controller writing on behalf
	// of an Application, that Application's namespace, which a step or component cannot move.
	from := obj.Namespace
	if appNS := obj.Labels[oam.LabelAppNamespace]; asController && appNS != "" {
		from = appNS
	}

	tmpl, resolved, err := h.resolveTemplate(ctx, obj.Spec.TemplateRef)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	if !resolved {
		// In the Config's own namespace, or for a system template in vela-system, the
		// template may follow later and admission defers to the controller as before; in
		// another namespace the create waits for it.
		if pending := legacyconfig.PendingTemplateError(tmpl, templateNS, obj.Spec.TemplateRef.Name, from); creating && pending != nil {
			return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", pending, req.UID))
		}
		return admission.ValidationResponse(true, "")
	}

	// May a Config here use that template (issue #7410 section 6)? The same namespace and a
	// system template need no user, nor does a binding the template recorded when migration
	// adopted it; a namespace-scoped template elsewhere is the requesting user's to read or
	// not, asked of the API server as that user. The controller's own write has no user to
	// ask, so for it a review is a refusal. Create only: templateRef is immutable (above), so
	// the answer at creation holds for the Config's lifetime.
	if access := legacyconfig.AccessToTemplate(tmpl, from); creating && access.Review != nil && !tmpl.Grandfathers(client.ObjectKeyFromObject(obj)) {
		if asController {
			return admission.Denied(fmt.Sprintf("%s; the controller writes this config with no user to ask (an application with the %s feature gate off, or migration), so it may use only a template in %s or a system one (requestUID=%s)",
				access.Reason, features.AuthenticateApplication, from, req.UID))
		}
		allowed, err := auth.UserCan(ctx, h.Client, req.UserInfo, *access.Review)
		if err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
		if !allowed {
			return admission.Denied(fmt.Sprintf("%s; %s may not (requestUID=%s)", access.Reason, req.UserInfo.Username, req.UID))
		}
	}

	if tmpl.Sensitive && obj.Spec.Properties != nil {
		return admission.Denied(fmt.Sprintf(
			"config template %s/%s is sensitive: spec.properties must not be set, use spec.propertiesFrom instead (requestUID=%s)",
			tmpl.Namespace, tmpl.Name, req.UID))
	}

	// Properties from a Secret are the controller's to check. The request names the Secret and
	// its namespace, and nothing proves who sent it, so admission must not read it: anything
	// derived from it (a schema mismatch, a render error, the template's own validation
	// message, or what its provider calls do with the values) would reach the caller. The
	// controller checks them once the Config is stored.
	if obj.Spec.PropertiesFrom != nil {
		return admission.ValidationResponse(true, "")
	}

	if err := checkInlineProperties(ctx, tmpl, obj); err != nil {
		return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), req.UID))
	}
	return admission.ValidationResponse(true, "")
}

// checkAccessRules refuses a Config of an access-rule template (the chart's, in the system
// definition namespace) that would not be honoured as written, and a namespace-sharing Config
// its author may not write. Sharing opens the namespace, so it needs update on the Namespace,
// a namespace administrator's right, not only the right to write Configs there. The controller
// has no user to ask, so it may write one only for an Application in the system definition
// namespace. Properties must be inline: a propertiesFrom Secret is editable by anyone with edit
// in the namespace.
func (h *ValidatingHandler) checkAccessRules(ctx context.Context, req admission.Request, obj *configv1alpha1.Config, asController bool) *admission.Response {
	ref := obj.Spec.TemplateRef
	if !accessrules.IsTemplate(ref.Name) || legacyconfig.TemplateRefNamespace(ref) != oam.SystemDefinitionNamespace {
		return nil
	}
	deny := func(format string, args ...interface{}) *admission.Response {
		resp := admission.Denied(fmt.Sprintf("%s (requestUID=%s)", fmt.Sprintf(format, args...), req.UID))
		return &resp
	}
	if obj.Spec.PropertiesFrom != nil {
		return deny("a %s Config takes its rules from spec.properties only, not spec.propertiesFrom", ref.Name)
	}
	var raw []byte
	if obj.Spec.Properties != nil {
		raw = obj.Spec.Properties.Raw
	}
	if _, err := accessrules.Parse(obj.Namespace, obj.Name, ref.Name, raw); err != nil {
		return deny("%s Config %s/%s: %v", ref.Name, obj.Namespace, obj.Name, err)
	}
	if ref.Name != accessrules.TemplateNamespaceSharing {
		return nil
	}
	ns := &corev1.Namespace{}
	if err := h.Client.Get(ctx, client.ObjectKey{Name: obj.Namespace}, ns); err != nil {
		resp := admission.Errored(http.StatusInternalServerError, fmt.Errorf("cannot read Namespace %s: %w", obj.Namespace, err))
		return &resp
	}
	if accessrules.Isolated(ns.Annotations) {
		return deny("Namespace %s is isolated (%s), so it cannot be shared", obj.Namespace, accessrules.AnnotationIsolated)
	}
	if asController {
		if obj.Labels[oam.LabelAppNamespace] == oam.SystemDefinitionNamespace {
			return nil
		}
		return deny("a %s Config opens Namespace %s, which needs update on it; the controller writes this config with no user to ask, so only an Application in %s may",
			ref.Name, obj.Namespace, oam.SystemDefinitionNamespace)
	}
	allowed, err := auth.UserCan(ctx, h.Client, req.UserInfo, authorizationv1.ResourceAttributes{Verb: "update", Resource: "namespaces", Name: obj.Namespace})
	if err != nil {
		resp := admission.Errored(http.StatusInternalServerError, err)
		return &resp
	}
	if !allowed {
		return deny("a %s Config opens Namespace %s, so it needs update on that Namespace: %s may not update Namespace %s",
			ref.Name, obj.Namespace, req.UserInfo.Username, obj.Namespace)
	}
	return nil
}

// checkPropertiesSecretAccess refuses a Config whose properties come from a Secret its author
// may not get. The controller reads that Secret as itself, and what it derives from the values
// (a schema mismatch, a render error, the template's validation message) is written to the
// Config's status, so naming a Secret must need the same access as reading it. Asked when the
// reference is set: on create, or on an update that adds it or names another Secret. The
// controller's own writes name only Secrets it wrote, and have no user to ask.
func (h *ValidatingHandler) checkPropertiesSecretAccess(ctx context.Context, req admission.Request, obj, oldObj *configv1alpha1.Config, asController bool) *admission.Response {
	ref := obj.Spec.PropertiesFrom
	if ref == nil || asController {
		return nil
	}
	if oldObj != nil && oldObj.Spec.PropertiesFrom != nil && oldObj.Spec.PropertiesFrom.SecretRef.Name == ref.SecretRef.Name {
		return nil
	}
	allowed, err := auth.UserCan(ctx, h.Client, req.UserInfo, authorizationv1.ResourceAttributes{
		Verb: "get", Group: "", Version: "v1", Resource: "secrets", Namespace: obj.Namespace, Name: ref.SecretRef.Name,
	})
	var resp admission.Response
	switch {
	case err != nil:
		resp = admission.Errored(http.StatusInternalServerError, err)
	case !allowed:
		resp = admission.Denied(fmt.Sprintf("spec.propertiesFrom names secret %s/%s, which %s may not get (requestUID=%s)",
			obj.Namespace, ref.SecretRef.Name, req.UserInfo.Username, req.UID))
	default:
		return nil
	}
	return &resp
}

// checkInlineProperties renders the template on the Config's inline properties, as the
// controller will: they must match its schema, pass its validation and render a Secret.
func checkInlineProperties(ctx context.Context, tmpl *legacyconfig.ResolvedTemplate, obj *configv1alpha1.Config) error {
	props, err := resolveProperties(obj)
	if err != nil {
		return err
	}
	if err := tmpl.CUE.ValidatePropertiesWithCueX(ctx, props); err != nil {
		return fmt.Errorf("properties do not match template schema: %w", err)
	}
	contextValue := icontext.ConfigRenderContext{Name: obj.Name, Namespace: obj.Namespace}
	val, err := tmpl.CUE.RunAndOutputWithCueX(ctx, contextValue, props)
	if err != nil && !velacue.IsFieldNotExist(err) {
		return fmt.Errorf("failed to render config template: %w", err)
	}
	if validReturns := val.LookupPath(cue.ParsePath(legacyconfig.TemplateValidationReturns)); validReturns.Exists() {
		var validation legacyconfig.Validation
		if err := validReturns.Decode(&validation); err != nil {
			return fmt.Errorf("template.validation.$returns format must be a validation object: %w", err)
		}
		if len(validation.Message) > 0 {
			return errors.New(validation.Message)
		}
	}
	if output := val.LookupPath(cue.ParsePath(legacyconfig.TemplateOutput)); output.Exists() {
		var secret corev1.Secret
		if err := output.Decode(&secret); err != nil {
			return fmt.Errorf("template.output format must be a secret: %w", err)
		}
	}
	return nil
}

// resolveTemplate mirrors the Config controller's CRD-first, ConfigMap-fallback lookup.
// resolved is false (with no error) both when the template doesn't exist yet (tmpl nil) and
// when a ConfigTemplate exists but is not usable yet (its schema not extracted: not
// reconciled, or a parse Error; tmpl carries its name, namespace and scope) - either way
// admission defers to the controller, which will surface a clear error on the Config once
// it reconciles. A system template misplaced outside vela-system is usable once its schema
// is there, as namespace scope, so it is checked.
func (h *ValidatingHandler) resolveTemplate(ctx context.Context, ref *configv1alpha1.ConfigTemplateReference) (*legacyconfig.ResolvedTemplate, bool, error) {
	tmpl, waiting, err := legacyconfig.ResolveConfigTemplate(ctx, h.Client, ref)
	switch {
	case errors.Is(err, legacyconfig.ErrTemplateNotFound):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case waiting:
		return tmpl, false, nil
	default:
		return tmpl, true, nil
	}
}

// resolveProperties decodes the Config's inline properties.
func resolveProperties(cfg *configv1alpha1.Config) (map[string]interface{}, error) {
	props := map[string]interface{}{}
	if cfg.Spec.Properties != nil && len(cfg.Spec.Properties.Raw) > 0 {
		if err := json.Unmarshal(cfg.Spec.Properties.Raw, &props); err != nil {
			return nil, fmt.Errorf("failed to decode spec.properties: %w", err)
		}
	}
	return props, nil
}

// RegisterValidatingHandler registers Config validation to the webhook server.
func RegisterValidatingHandler(mgr manager.Manager) {
	server := mgr.GetWebhookServer()
	handler := &ValidatingHandler{
		Client:  mgr.GetClient(),
		Decoder: admission.NewDecoder(mgr.GetScheme()),
	}
	if userInfo := utils.GetUserInfoFromConfig(mgr.GetConfig()); userInfo != nil {
		handler.ControllerUser = userInfo.Username
	}
	server.Register("/validating-config-oam-dev-v1alpha1-configs", &webhook.Admission{Handler: handler})
}
