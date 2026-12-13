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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"cuelang.org/go/cue"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrlHandler "sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	icontext "github.com/oam-dev/kubevela/pkg/config/context"
	oamctrl "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	"github.com/oam-dev/kubevela/pkg/cue/script"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

// Reconciler reconciles a Config object.
type Reconciler struct {
	client.Client
	// apiReader reads what the cache does not hold (the Config CRD's metadata); nil uses Client
	apiReader            client.Reader
	Scheme               *runtime.Scheme
	record               event.Recorder
	concurrentReconciles int
	applicator           apply.Applicator
}

// Reconcile is the main logic for the Config controller.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	klog.InfoS("Reconciling Config", "name", req.Name, "namespace", req.Namespace)

	var cfg configv1alpha1.Config
	if err := r.Get(ctx, req.NamespacedName, &cfg); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// Reached through a Secret watch as well, which the predicate on Configs does not see.
	if sourceCacheConfig(&cfg) {
		return ctrl.Result{}, nil
	}
	// every status write below describes this spec
	cfg.Status.ObservedGeneration = cfg.Generation

	// the materialized Secret is owned by the Config, so no finalizer is needed
	if cfg.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}

	// The Nacos endpoint marker follows the Config before anything can fail too: an owner
	// who takes it back from a Config in Error has taken it back from its Secret.
	if err := r.syncNacosEndpointMarker(ctx, &cfg); err != nil {
		return r.markError(ctx, &cfg, err)
	}

	// spec.propertiesFrom makes the Config sensitive whatever its template says, so its
	// Secret is marked before anything can fail, the template's resolution included: a
	// template deleted, in Error or not yet Available leaves the Secret refused too.
	if cfg.Spec.PropertiesFrom != nil {
		if err := r.markSecretSensitive(ctx, &cfg); err != nil {
			return r.markError(ctx, &cfg, err)
		}
	}

	if cfg.Spec.Properties != nil && cfg.Spec.PropertiesFrom != nil {
		return r.markError(ctx, &cfg, legacyconfig.ErrMutuallyExclusiveProperties)
	}

	var tmpl *legacyconfig.ResolvedTemplate
	if cfg.Spec.TemplateRef != nil {
		resolved, waiting, err := r.resolveTemplate(ctx, cfg.Spec.TemplateRef)
		if err != nil {
			return r.markError(ctx, &cfg, err)
		}
		if waiting {
			return r.markError(ctx, &cfg, fmt.Errorf("config template %s/%s is not Available yet", legacyconfig.TemplateRefNamespace(cfg.Spec.TemplateRef), cfg.Spec.TemplateRef.Name))
		}
		tmpl = resolved
	}
	// The cross-namespace access rule (pkg/config.AccessToTemplate) is not repeated here: its
	// only non-structural answer is a SubjectAccessReview for the requesting user, and a
	// reconciler has none. The webhook answered it when the Config was admitted; a Config
	// admitted with the webhooks off is the operator's decision, as every other admission rule.
	// A misplaced system template reads as namespace-scoped (ResolvedTemplate.EffectiveScope),
	// so at admission a Config elsewhere that names it meets the review like any other
	// cross-namespace reference, not a system template's free pass.

	// A sensitive template marks the Secret this Config owns as soon as it resolves,
	// before any step below can fail, so readers refuse it while the Config sits in
	// Error: inline properties on a template since turned sensitive are refused next.
	if cfg.Spec.PropertiesFrom == nil && tmpl != nil && tmpl.Sensitive {
		if err := r.markSecretSensitive(ctx, &cfg); err != nil {
			return r.markError(ctx, &cfg, err)
		}
	}

	// defense in depth: the validating webhook already blocks this, but a Config applied
	// before its sensitive template first becomes Available can slip past admission.
	if tmpl != nil && tmpl.Sensitive && cfg.Spec.Properties != nil {
		return r.markError(ctx, &cfg, fmt.Errorf("config template %s/%s is sensitive: spec.properties must not be set, use spec.propertiesFrom instead", tmpl.Namespace, tmpl.Name))
	}

	// the webhook's check of the template's nacos block, repeated here for a template
	// that reached the cluster with the webhooks off
	if err := validateExpandedWriter(ctx, tmpl); err != nil {
		return r.markError(ctx, &cfg, err)
	}

	props, err := r.resolveProperties(ctx, &cfg)
	if err != nil {
		return r.markError(ctx, &cfg, err)
	}

	// one compile serves the Secret, the outputs and the nacos block
	rendered, err := renderTemplate(ctx, &cfg, tmpl, props)
	if err != nil {
		return r.markError(ctx, &cfg, redactPropertiesError(&cfg, tmpl, props, err))
	}
	secret, outputs, err := r.renderSecret(&cfg, tmpl, rendered, props)
	if err != nil {
		return r.markError(ctx, &cfg, redactPropertiesError(&cfg, tmpl, props, err))
	}

	nacosData, err := renderExpandedWriter(tmpl, rendered)
	if err != nil {
		return r.markError(ctx, &cfg, redactPropertiesError(&cfg, tmpl, props, err))
	}

	if err := controllerutil.SetControllerReference(&cfg, secret, r.Scheme); err != nil {
		return r.markError(ctx, &cfg, err)
	}

	var evidence legacyconfig.UpgradeEvidence
	if legacyconfig.CreatedByMigration(&cfg) {
		// only a migration-created Config adopts what a legacy Secret lists; evidence that
		// cannot be read leaves no list trusted
		evidence = r.upgradeEvidence(ctx)
	}
	written, legacyOutputs, err := r.applySecret(ctx, &cfg, secret, evidence)
	if err != nil {
		return r.markError(ctx, &cfg, redactApplyError(&cfg, props, secret, err))
	}

	if err := r.applyOutputs(ctx, &cfg, outputs, legacyOutputs, written, evidence.Cutoff); err != nil {
		return r.markError(ctx, &cfg, redactApplyError(&cfg, props, secret, err))
	}

	cfg.Status.Phase = configv1alpha1.ConfigPhaseAvailable
	cfg.Status.SecretRef = &corev1.LocalObjectReference{Name: secret.Name}
	cfg.Status.SetConditions(condition.ReconcileSuccess())

	// The Secret holds this spec's content now, so a distribution that copied an older one
	// is published again. Like Nacos below, a failure leaves the phase Available and retries.
	if err := r.publishDistributions(ctx, &cfg, legacyconfig.DistributionVersion(written)); err != nil {
		if uerr := r.UpdateStatus(ctx, &cfg); uerr != nil {
			return ctrl.Result{}, uerr
		}
		return ctrl.Result{}, err
	}

	// The Secret and the outputs are in place, so the phase is Available whatever Nacos
	// says; a Nacos failure lives on the NacosSynced condition and is retried with the
	// controller's backoff.
	if err := r.syncNacos(ctx, &cfg, nacosData); err != nil {
		if uerr := r.UpdateStatus(ctx, &cfg); uerr != nil {
			return ctrl.Result{}, uerr
		}
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, r.UpdateStatus(ctx, &cfg)
}

// configSensitive decides the Secret's sensitive annotation: a sensitive template, or
// spec.propertiesFrom, template or not. Properties kept in a Secret are sensitive whatever
// the template says, so readers return no input properties for them. Reconcile applies the
// same rule early in two halves: spec.propertiesFrom before the template resolves, a
// sensitive template as soon as it does.
func configSensitive(cfg *configv1alpha1.Config, tmpl *legacyconfig.ResolvedTemplate) bool {
	return cfg.Spec.PropertiesFrom != nil || (tmpl != nil && tmpl.Sensitive)
}

// markSecretSensitive marks the Secret this Config owns sensitive, if it is not already. A
// Secret it does not own, or none yet, is left alone; the render marks a new one.
func (r *Reconciler) markSecretSensitive(ctx context.Context, cfg *configv1alpha1.Config) error {
	name := cfg.Name
	if cfg.Status.SecretRef != nil {
		name = cfg.Status.SecretRef.Name
	}
	var secret corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: cfg.Namespace, Name: name}, &secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(&secret, cfg) || legacyconfig.SecretSensitive(&secret) {
		return nil
	}
	patch := client.MergeFrom(secret.DeepCopy())
	metav1.SetMetaDataAnnotation(&secret.ObjectMeta, apitypes.AnnotationConfigSensitive, legacyconfig.SensitiveAnnotationValue)
	if err := r.Patch(ctx, &secret, patch); err != nil {
		return fmt.Errorf("failed to mark secret %s/%s sensitive: %w", secret.Namespace, secret.Name, err)
	}
	return nil
}

// syncNacosEndpointMarker brings the AnnotationConfigNacosEndpoint marker on the Secret this
// Config owns in line with the Config's own annotation. A Secret it does not own, or none
// yet, is left alone; applySecret writes the marker on a new one.
func (r *Reconciler) syncNacosEndpointMarker(ctx context.Context, cfg *configv1alpha1.Config) error {
	name := cfg.Name
	if cfg.Status.SecretRef != nil {
		name = cfg.Status.SecretRef.Name
	}
	var secret corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: cfg.Namespace, Name: name}, &secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	marked := legacyconfig.NacosEndpointMarked(cfg)
	if !metav1.IsControlledBy(&secret, cfg) || legacyconfig.NacosEndpointMarked(&secret) == marked {
		return nil
	}
	patch := client.MergeFrom(secret.DeepCopy())
	if marked {
		metav1.SetMetaDataAnnotation(&secret.ObjectMeta, apitypes.AnnotationConfigNacosEndpoint, legacyconfig.NacosEndpointAnnotationValue)
	} else {
		delete(secret.Annotations, apitypes.AnnotationConfigNacosEndpoint)
	}
	if err := r.Patch(ctx, &secret, patch); err != nil {
		return fmt.Errorf("failed to sync the nacos endpoint marker on secret %s/%s: %w", secret.Namespace, secret.Name, err)
	}
	return nil
}

// resolveTemplate looks up the referenced template, CRD first, falling back to a
// legacy ConfigMap. waiting is true if the ConfigTemplate exists but is not usable yet:
// its schema is not extracted (not reconciled yet, or a parse Error).
func (r *Reconciler) resolveTemplate(ctx context.Context, ref *configv1alpha1.ConfigTemplateReference) (*legacyconfig.ResolvedTemplate, bool, error) {
	return legacyconfig.ResolveConfigTemplate(ctx, r.Client, ref)
}

func (r *Reconciler) resolveProperties(ctx context.Context, cfg *configv1alpha1.Config) (map[string]interface{}, error) {
	props := map[string]interface{}{}
	switch {
	case cfg.Spec.Properties != nil:
		if len(cfg.Spec.Properties.Raw) > 0 {
			if err := json.Unmarshal(cfg.Spec.Properties.Raw, &props); err != nil {
				return nil, fmt.Errorf("failed to decode spec.properties: %w", err)
			}
		}
	case cfg.Spec.PropertiesFrom != nil:
		key := cfg.Spec.PropertiesFrom.SecretRef.Key
		if key == "" {
			key = legacyconfig.DefaultPropertiesSecretKey
		}
		var secret corev1.Secret
		if err := r.Get(ctx, client.ObjectKey{Namespace: cfg.Namespace, Name: cfg.Spec.PropertiesFrom.SecretRef.Name}, &secret); err != nil {
			return nil, fmt.Errorf("failed to load spec.propertiesFrom secret: %w", err)
		}
		raw, ok := secret.Data[key]
		if !ok {
			return nil, fmt.Errorf("secret %s/%s has no key %q", secret.Namespace, secret.Name, key)
		}
		if len(raw) > 0 {
			// the decoder's message quotes the bytes it stopped at, which are the Secret's
			if err := json.Unmarshal(raw, &props); err != nil {
				return nil, fmt.Errorf("failed to decode properties from secret key %s: the value is not a JSON object", key)
			}
		}
	}
	return props, nil
}

// redactPropertiesError keeps a Secret's values out of the Config's status. Properties from
// spec.propertiesFrom are read by the controller, and the status is read by anyone who may get
// the Config, so what a failed render says about them must not repeat them: a CUE conflict
// quotes the value, and a template's validation message is whatever its author wrote, the
// parameters included. A schema mismatch is reported by its field, a system template's
// validation message (the platform wrote it) with every property value in it masked, and
// anything else by what failed. Inline
// properties are in the Config already, so their errors are left whole.
func redactPropertiesError(cfg *configv1alpha1.Config, tmpl *legacyconfig.ResolvedTemplate, props map[string]interface{}, err error) error {
	if err == nil || cfg.Spec.PropertiesFrom == nil || tmpl == nil {
		return err
	}
	// What the status no longer says is still the admin's to read: the controller log gets the
	// error with the properties' values masked, which keeps its fields and its CUE positions.
	klog.InfoS("config render failed; the status carries a redacted message", "config", klog.KObj(cfg), "err", maskValues(err.Error(), props))
	var policy *outputPolicyError
	if errors.As(err, &policy) {
		// a refusal of an output's kind is about the template, not the values; an output's
		// name can still come from a property
		return errors.New(maskValues(err.Error(), props))
	}
	ref := cfg.Spec.PropertiesFrom.SecretRef
	key := ref.Key
	if key == "" {
		key = legacyconfig.DefaultPropertiesSecretKey
	}
	source := fmt.Sprintf("the properties from secret %s key %s", ref.Name, key)
	var paramErr *script.ParameterError
	if errors.As(err, &paramErr) {
		return fmt.Errorf("%s do not match the schema of config template %s/%s at field %q", source, tmpl.Namespace, tmpl.Name, paramErr.Name)
	}
	var validation *legacyconfig.Validation
	if errors.As(err, &validation) {
		if tmpl.EffectiveScope() == configv1alpha1.ConfigTemplateScopeSystem {
			// the platform wrote it, but it can still quote a property: mask every one it does
			return &legacyconfig.Validation{Result: validation.Result, Message: maskValues(validation.Message, props)}
		}
		return fmt.Errorf("%s failed the validation of config template %s/%s (its message is withheld: it may repeat the secret's values)", source, tmpl.Namespace, tmpl.Name)
	}
	return fmt.Errorf("%s do not render with config template %s/%s (the details are withheld: they may repeat the secret's values)", source, tmpl.Namespace, tmpl.Name)
}

// redactApplyError masks properties from a Secret in an error from writing the rendered
// Secret or outputs: the API server quotes a value it refuses (Invalid value: "..."), and an
// admission webhook may quote the object it denies, the rendered Secret's data included.
// A Kubernetes API error stays one (its status masked too), so markError still tells a write
// conflict from a failure.
func redactApplyError(cfg *configv1alpha1.Config, props map[string]interface{}, rendered *corev1.Secret, err error) error {
	if err == nil || cfg.Spec.PropertiesFrom == nil {
		return err
	}
	m := newMasker(props, rendered)
	masked := m.applyError(err.Error())
	if masked == err.Error() {
		return err
	}
	klog.InfoS("config apply failed; the status carries a masked message", "config", klog.KObj(cfg), "err", masked)
	var api apierrors.APIStatus
	if errors.As(err, &api) {
		status := api.Status()
		status.Message = m.applyError(status.Message)
		if status.Details != nil {
			details := status.Details.DeepCopy()
			details.Name = m.applyError(details.Name)
			for i := range details.Causes {
				details.Causes[i].Message = m.applyError(details.Causes[i].Message)
				details.Causes[i].Field = m.applyError(details.Causes[i].Field)
			}
			status.Details = details
		}
		return &maskedAPIError{msg: masked, status: status}
	}
	return errors.New(masked)
}

// maskedAPIError is a Kubernetes API error whose message and status were masked: it keeps
// the status's reason and code for apierrors.IsConflict and friends.
type maskedAPIError struct {
	msg    string
	status metav1.Status
}

func (e *maskedAPIError) Error() string         { return e.msg }
func (e *maskedAPIError) Status() metav1.Status { return e.status }

// minMaskedLength is the shortest property value maskValues replaces: masking shorter ones would
// mangle the message's own words, and they carry next to nothing. An API server's
// "Invalid value" in an apply error is masked whatever its length.
const minMaskedLength = 4

// invalidValue is how a Kubernetes field error quotes the value it refused: %q for a string,
// bare for a number or a bool.
var invalidValue = regexp.MustCompile(`Invalid value: ("(?:[^"\\]|\\.)*"|[^\s:,]+)`)

// maskValues replaces in msg every value props holds, at any depth, with <redacted>.
func maskValues(msg string, props interface{}) string {
	return newMasker(props, nil).mask(msg)
}

// masker holds every form a secret value can take in an error message, longest first, so a
// value that contains another is masked whole.
type masker struct{ forms []string }

func newMasker(props interface{}, rendered *corev1.Secret) *masker {
	seen := map[string]bool{}
	var forms []string
	add := func(v string) {
		if len(v) < minMaskedLength || seen[v] {
			return
		}
		seen[v] = true
		forms = append(forms, v)
	}
	// addAll adds v as it is, as a Go or JSON string literal writes it (an error message
	// quoting it, or quoting a JSON document holding it), and base64-encoded (a Secret's data)
	addAll := func(v string) {
		if len(v) < minMaskedLength {
			return
		}
		add(v)
		for _, lit := range []string{quoteInner(v), jsonInner(v, true), jsonInner(v, false)} {
			add(lit)
			add(quoteInner(lit))
		}
		add(base64.StdEncoding.EncodeToString([]byte(v)))
		add(base64.RawStdEncoding.EncodeToString([]byte(v)))
		add(base64.URLEncoding.EncodeToString([]byte(v)))
	}
	var walk func(interface{})
	walk = func(props interface{}) {
		switch v := props.(type) {
		case map[string]interface{}:
			for _, item := range v {
				walk(item)
			}
			if b, err := json.Marshal(v); err == nil && len(v) > 0 {
				addAll(string(b))
			}
		case []interface{}:
			for _, item := range v {
				walk(item)
			}
			if b, err := json.Marshal(v); err == nil && len(v) > 0 {
				addAll(string(b))
			}
		case string:
			addAll(v)
		case float64:
			addAll(strconv.FormatFloat(v, 'f', -1, 64))
		case json.Number:
			addAll(v.String())
		case int, int64:
			addAll(fmt.Sprint(v))
		}
	}
	walk(props)
	if rendered != nil {
		for _, v := range rendered.Data {
			addAll(string(v))
		}
		for _, v := range rendered.StringData {
			addAll(v)
		}
	}
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	return &masker{forms: forms}
}

func (m *masker) mask(msg string) string {
	for _, form := range m.forms {
		msg = strings.ReplaceAll(msg, form, "<redacted>")
	}
	return msg
}

// applyError masks an API server's quoted values as well as the secret values themselves.
func (m *masker) applyError(msg string) string {
	return invalidValue.ReplaceAllString(m.mask(msg), `Invalid value: "<redacted>"`)
}

// quoteInner is v as a Go string literal writes it, without the quotes.
func quoteInner(v string) string {
	q := strconv.Quote(v)
	return q[1 : len(q)-1]
}

// jsonInner is v as a JSON string writes it, without the quotes, with or without the HTML
// escapes of encoding/json.
func jsonInner(v string, escapeHTML bool) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(escapeHTML)
	if err := enc.Encode(v); err != nil {
		return v
	}
	out := strings.TrimSuffix(b.String(), "\n")
	return out[1 : len(out)-1]
}

// renderTemplate compiles the Config's template once, for the Secret, the outputs and
// the nacos block (legacyconfig.RenderTemplate holds the one rule on partial renders).
// A Config without a template has nothing to render.
func renderTemplate(ctx context.Context, cfg *configv1alpha1.Config, tmpl *legacyconfig.ResolvedTemplate, props map[string]interface{}) (cue.Value, error) {
	if tmpl == nil {
		return cue.Value{}, nil
	}
	contextValue := icontext.ConfigRenderContext{Name: cfg.Name, Namespace: cfg.Namespace}
	val, err := legacyconfig.RenderTemplate(ctx, tmpl.CUE, tmpl.ExpandedWriter, contextValue, props)
	if err != nil {
		return cue.Value{}, fmt.Errorf("failed to render config template: %w", err)
	}
	return val, nil
}

// renderSecret builds the Secret and the outputs from the rendered template value.
func (r *Reconciler) renderSecret(cfg *configv1alpha1.Config, tmpl *legacyconfig.ResolvedTemplate, val cue.Value, props map[string]interface{}) (*corev1.Secret, []*unstructured.Unstructured, error) {
	secret := &corev1.Secret{}
	var outputs []*unstructured.Unstructured

	if tmpl != nil {
		validReturns := val.LookupPath(cue.ParsePath(legacyconfig.TemplateValidationReturns))
		if validReturns.Exists() {
			var validation legacyconfig.Validation
			if err := validReturns.Decode(&validation); err != nil {
				return nil, nil, fmt.Errorf("template.validation.$returns format must be a validation object: %w", err)
			}
			if len(validation.Message) > 0 {
				return nil, nil, &validation
			}
		}

		output := val.LookupPath(cue.ParsePath(legacyconfig.TemplateOutput))
		if output.Exists() {
			if err := output.Decode(secret); err != nil {
				return nil, nil, fmt.Errorf("template.output format must be a secret: %w", err)
			}
		}
		// the materialized Secret is the template's output too (checkOutputs)
		stripIdentityMarks(secret)
		if secret.Type == corev1.SecretTypeServiceAccountToken && tmpl.EffectiveScope() != configv1alpha1.ConfigTemplateScopeSystem {
			return nil, nil, &outputPolicyError{err: serviceAccountTokenError(tmpl, "template.output")}
		}
		if secret.Type == "" {
			// matches the legacy Factory.ParseConfig fallback
			secret.Type = corev1.SecretType(fmt.Sprintf("%s/%s", "", tmpl.Name))
		}

		var err error
		outputs, err = renderOutputs(val, cfg.Namespace)
		if err != nil {
			return nil, nil, err
		}
		if err := checkOutputs(r.RESTMapper(), tmpl, cfg.Namespace, outputs); err != nil {
			return nil, nil, &outputPolicyError{err: err}
		}

		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}
		secret.Labels[apitypes.LabelConfigCatalog] = apitypes.VelaCoreConfig
		secret.Labels[apitypes.LabelConfigType] = tmpl.Name
		secret.Labels[apitypes.LabelConfigScope] = tmpl.Scope

		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		secret.Annotations[apitypes.AnnotationConfigTemplateNamespace] = tmpl.Namespace
	} else {
		secret.Labels = map[string]string{
			apitypes.LabelConfigCatalog: apitypes.VelaCoreConfig,
		}
		secret.Annotations = map[string]string{}
	}
	// a template-less Config has no annotation unless spec.propertiesFrom makes it sensitive
	if sensitive := configSensitive(cfg, tmpl); sensitive || tmpl != nil {
		secret.Annotations[apitypes.AnnotationConfigSensitive] = fmt.Sprintf("%t", sensitive)
	}

	if secret.Name == "" {
		secret.Name = cfg.Name
	}
	secret.Namespace = cfg.Namespace
	secret.Annotations[apitypes.AnnotationConfigAlias] = cfg.Spec.Alias
	secret.Annotations[apitypes.AnnotationConfigDescription] = cfg.Spec.Description

	propsJSON, err := json.Marshal(props)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to encode properties: %w", err)
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	// matches the key the legacy Factory.ReadConfig/ListConfigs read
	secret.Data[legacyconfig.SaveInputPropertiesKey] = propsJSON

	if len(outputs) > 0 {
		refs := make([]corev1.ObjectReference, 0, len(outputs))
		for _, obj := range outputs {
			refs = append(refs, corev1.ObjectReference{
				Kind:       obj.GetKind(),
				Namespace:  obj.GetNamespace(),
				Name:       obj.GetName(),
				APIVersion: obj.GetAPIVersion(),
			})
		}
		refsJSON, err := json.Marshal(refs)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to encode object references: %w", err)
		}
		// matches the key the legacy Factory.ParseConfig writes, so tooling that
		// discovers a config's companion objects through the Secret works for both.
		secret.Data[legacyconfig.SaveObjectReferenceKey] = refsJSON
	}

	return secret, outputs, nil
}

// renderOutputs decodes template.outputs (name -> arbitrary object) into unstructured
// objects, forcing each into the Config's own namespace to prevent cross-namespace writes.
func renderOutputs(val cue.Value, namespace string) ([]*unstructured.Unstructured, error) {
	outputsVal := val.LookupPath(cue.ParsePath(legacyconfig.TemplateOutputs))
	if !outputsVal.Exists() {
		return nil, nil
	}
	var objects map[string]interface{}
	if err := outputsVal.Decode(&objects); err != nil {
		return nil, fmt.Errorf("template.outputs format must be a map of objects: %w", err)
	}

	names := make([]string, 0, len(objects))
	for name := range objects {
		names = append(names, name)
	}
	sort.Strings(names)

	result := make([]*unstructured.Unstructured, 0, len(names))
	for _, name := range names {
		obj, ok := objects[name].(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("template.outputs.%s must be an object", name)
		}
		u := &unstructured.Unstructured{Object: obj}
		if u.GetAPIVersion() == "" || u.GetKind() == "" {
			return nil, fmt.Errorf("template.outputs.%s must set apiVersion and kind", name)
		}
		if u.GetName() == "" {
			return nil, fmt.Errorf("template.outputs.%s must set metadata.name", name)
		}
		u.SetNamespace(namespace)
		result = append(result, u)
	}
	return result, nil
}

// checkOutputs holds a template's outputs to what the controller may write for it. The
// controller applies them with its own identity, and whoever can write a ConfigTemplate, or a
// config-template-* ConfigMap, and a Config in a namespace authors them, so:
//
//   - every output must be a kind the cluster serves, and only a system template, for a Config in
//     vela-system, may emit a cluster-scoped one. renderOutputs forces the Config's namespace,
//     but the API server drops a namespace on a cluster-scoped kind and creates the object
//     anyway (a ClusterRoleBinding, a Namespace, a webhook configuration), so the scope is
//     looked up here before anything is written. A system template's author is the platform,
//     and catalog templates render cluster-scoped kinds (Prism's Grafana), but any namespace
//     may use a system template: a cluster-scoped object is outside every tenant's namespace,
//     its name is shared by all of them, and it outlives the Config, so only a Config the
//     platform writes may have one. A namespaced Config cannot own such an object, so it is
//     marked with annotationOutputOf instead and left in place when the Config is deleted;
//   - a template outside vela-system may not emit a Secret of type
//     kubernetes.io/service-account-token, which would mint a token for any ServiceAccount in
//     the namespace;
//   - no template may emit a ConfigMap named config-template-*, which would be read as a legacy
//     config template, and in vela-system as a system one;
//   - only a system template, which lives in vela-system and only the platform can write,
//     may emit kinds that carry privilege: RBAC objects, and KubeVela's own kinds (an
//     Application the controller runs, a Config the Config webhook trusts on the controller's
//     writes, definitions, trackers). Anywhere else that would hand the template's author the
//     controller's rights, since nothing impersonates them here;
//   - no output keeps the identity an Application runs as (app.oam.dev/username, group and
//     service-account-name, which the Application webhook leaves alone on the controller's writes) or the
//     app.oam.dev/namespace label the Config webhook reads on them. Those are the controller's
//     to set when it writes on behalf of someone, never a template's.
func checkOutputs(mapper meta.RESTMapper, tmpl *legacyconfig.ResolvedTemplate, namespace string, outputs []*unstructured.Unstructured) error {
	system := tmpl.EffectiveScope() == configv1alpha1.ConfigTemplateScopeSystem
	for _, obj := range outputs {
		gvk := obj.GroupVersionKind()
		mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			return fmt.Errorf("output object %s %s: the kind is not served by the cluster: %w", gvk.Kind, obj.GetName(), err)
		}
		if mapping.Scope.Name() != meta.RESTScopeNameNamespace {
			if !system {
				return fmt.Errorf("output object %s %s is cluster-scoped: only a system template in %s may emit cluster-scoped objects; template %s/%s is namespace-scoped",
					gvk.Kind, obj.GetName(), apitypes.DefaultKubeVelaNS, tmpl.Namespace, tmpl.Name)
			}
			if namespace != apitypes.DefaultKubeVelaNS {
				return fmt.Errorf("output object %s %s is cluster-scoped: only a Config in %s may have cluster-scoped outputs; this Config is in %s",
					gvk.Kind, obj.GetName(), apitypes.DefaultKubeVelaNS, namespace)
			}
			// renderOutputs gave it the Config's namespace; the Secret's objects-reference records it as applied
			obj.SetNamespace("")
		}
		if gvk.Group == "" && gvk.Kind == "ConfigMap" && strings.HasPrefix(obj.GetName(), legacyconfig.TemplateConfigMapNamePrefix) {
			return fmt.Errorf("output object ConfigMap %s would be read as a config template: its name starts with %s", obj.GetName(), legacyconfig.TemplateConfigMapNamePrefix)
		}
		if !system && gvk.Group == "" && gvk.Kind == "Secret" {
			if secretType, _, _ := unstructured.NestedString(obj.Object, "type"); secretType == string(corev1.SecretTypeServiceAccountToken) {
				return serviceAccountTokenError(tmpl, "output object Secret "+obj.GetName())
			}
		}
		if !system && privilegedOutputGroup(gvk.Group) {
			return fmt.Errorf("output object %s %s: only a system template in %s may emit %s objects; template %s/%s is namespace-scoped",
				gvk.Kind, obj.GetName(), apitypes.DefaultKubeVelaNS, gvk.Group, tmpl.Namespace, tmpl.Name)
		}
		stripIdentityMarks(obj)
	}
	return nil
}

// serviceAccountTokenError refuses a service account token from a template outside vela-system.
func serviceAccountTokenError(tmpl *legacyconfig.ResolvedTemplate, what string) error {
	return fmt.Errorf("%s: only a system template in %s may emit a Secret of type %s; template %s/%s is namespace-scoped",
		what, apitypes.DefaultKubeVelaNS, corev1.SecretTypeServiceAccountToken, tmpl.Namespace, tmpl.Name)
}

// outputPolicyError is a refusal by checkOutputs: about the template's kinds, not the values it
// was given, so redactPropertiesError keeps its message (masked).
type outputPolicyError struct{ err error }

func (e *outputPolicyError) Error() string { return e.err.Error() }
func (e *outputPolicyError) Unwrap() error { return e.err }

// privilegedOutputGroup reports the API groups whose objects grant or exercise rights beyond the
// object itself: RBAC, and KubeVela's own (core.oam.dev, config.oam.dev and the rest of
// *.oam.dev), whose controllers act on what the objects say.
func privilegedOutputGroup(group string) bool {
	return group == rbacv1.GroupName || group == "oam.dev" || strings.HasSuffix(group, ".oam.dev")
}

// stripIdentityMarks removes what would let an output speak for someone: the identity an
// Application runs as, and the namespace a controller write is made for.
func stripIdentityMarks(obj metav1.Object) {
	if annotations := obj.GetAnnotations(); annotations != nil {
		_, user := annotations[oam.AnnotationApplicationUsername]
		_, group := annotations[oam.AnnotationApplicationGroup]
		_, account := annotations[oam.AnnotationApplicationServiceAccountName]
		if user || group || account {
			delete(annotations, oam.AnnotationApplicationUsername)
			delete(annotations, oam.AnnotationApplicationGroup)
			delete(annotations, oam.AnnotationApplicationServiceAccountName)
			obj.SetAnnotations(annotations)
		}
	}
	if labels := obj.GetLabels(); labels != nil {
		if _, ok := labels[oam.LabelAppNamespace]; ok {
			delete(labels, oam.LabelAppNamespace)
			obj.SetLabels(labels)
		}
	}
}

// applySecret creates or updates the materialized output Secret. It refuses to
// adopt a pre-existing Secret not already controlled by this Config, so a user who
// can only create Configs can't use the manager's Secret RBAC to overwrite an
// unrelated Secret via a name collision. The one exception is a legacy config Secret
// a migration-created Config stands for (adoptableLegacySecret). For such a Config the
// output objects that Secret recorded are returned, so applyOutputs may adopt them too.
// It returns the Secret as written, or as found when it needed no write.
func (r *Reconciler) applySecret(ctx context.Context, cfg *configv1alpha1.Config, secret *corev1.Secret, evidence legacyconfig.UpgradeEvidence) (*corev1.Secret, []corev1.ObjectReference, error) {
	existing := &corev1.Secret{ObjectMeta: secret.ObjectMeta}
	var legacyOutputs []corev1.ObjectReference
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, existing, func() error {
		if existing.UID != "" && !metav1.IsControlledBy(existing, cfg) && !adoptableLegacySecret(existing, cfg) {
			return fmt.Errorf("secret %s/%s already exists and is not owned by this Config", existing.Namespace, existing.Name)
		}
		if existing.UID != "" && legacyconfig.CreatedByMigration(cfg) && existing.Annotations[apitypes.AnnotationConfigAdoptBy] == cfg.Name {
			// What the legacy config rendered, read before the render below replaces it, and
			// only while the Secret is as the upgrade record has it: the mark and the
			// migration label are the migration's, but a Config author who can also write the
			// Secret could set both, and an objects-reference edited since would hand the
			// Config an object it did not create (upgrade_record.go). Migration vets the list
			// itself and adopts what it accepts; a list changed since the upgrade, or one that
			// does not parse, adopts nothing here.
			if evidence.SecretUnchanged(existing) {
				if refs, err := legacyconfig.ObjectReferences(existing); err == nil {
					legacyOutputs = refs
				}
			}
		}
		// Merge, not replace. The Secret is this Config's to reconcile, but not
		// everything on it is this Config's to own: an operator labels it for
		// cost allocation, another controller marks it, KubeVela's own source
		// cache records what the entry is for. Replacing wholesale destroyed all
		// of it within seconds of being written, with nothing to say why.
		//
		// Keys this Config sets - its own, plus whatever the template's output
		// declares - are reconciled to the desired value. A key it dropped since
		// the last pass is left behind rather than removed; erring towards
		// keeping is the safe direction when the alternative deletes somebody
		// else's metadata.
		existing.Labels = mergeMeta(existing.Labels, secret.Labels)
		// A Secret marked sensitive stays sensitive: no admission refuses a legacy template
		// ConfigMap's annotation edited to false, or a ConfigTemplate turned off with the
		// webhooks off where the API server drops the CRD rule, and what was refused to
		// readers is not handed back. Deleting and recreating the Config resets it.
		wasSensitive := legacyconfig.SecretSensitive(existing)
		existing.Annotations = mergeMeta(existing.Annotations, secret.Annotations)
		if wasSensitive {
			existing.Annotations[apitypes.AnnotationConfigSensitive] = legacyconfig.SensitiveAnnotationValue
		}
		delete(existing.Annotations, apitypes.AnnotationConfigAdoptBy) // the mark has done its work
		// The Nacos endpoint marker is the Config owner's leave and follows the Config's
		// own annotation: neither the template's output nor a hand edit of the Secret
		// grants it, and removing it from the Config takes it away.
		if legacyconfig.NacosEndpointMarked(cfg) {
			existing.Annotations[apitypes.AnnotationConfigNacosEndpoint] = legacyconfig.NacosEndpointAnnotationValue
		} else {
			delete(existing.Annotations, apitypes.AnnotationConfigNacosEndpoint)
		}
		existing.Data = secret.Data
		existing.StringData = secret.StringData
		existing.Type = secret.Type
		existing.OwnerReferences = secret.OwnerReferences
		return nil
	})
	return existing, legacyOutputs, err
}

// adoptableLegacySecret reports a legacy config Secret this Config may take: one the
// migration library marked for it (AnnotationConfigAdoptBy names this Config) that nothing
// controls, or that a Config of this name and another UID did (deleted and recreated). The
// library creates the Config and then sets the Secret's owner reference; a reconcile between
// the two found the Secret unowned and reported Error until the next one, so the workflow
// step waiting on the Config, or a user watching it, saw an Error that was never final. The
// controller sets that owner reference itself now. The mark is the proof: writing it takes
// write access to the Secret, which a Config author alone does not have, so a hand-made
// Config cannot claim a Secret by name, with or without the migration label. The Config
// must carry that label as well: the mark goes on before the Config exists, and a Config of
// the name created by hand in that gap must not collect it. Any other Config, and any other
// Secret, still gets the refusal.
func adoptableLegacySecret(existing *corev1.Secret, cfg *configv1alpha1.Config) bool {
	if !legacyconfig.CreatedByMigration(cfg) || existing.Annotations[apitypes.AnnotationConfigAdoptBy] != cfg.Name || existing.Labels[apitypes.LabelConfigCatalog] != apitypes.VelaCoreConfig {
		return false
	}
	owner := metav1.GetControllerOf(existing)
	return owner == nil || (legacyconfig.IsConfigOwnerRef(*owner) && owner.Name == cfg.Name)
}

// adoptableLegacyOutput reports an output object a migration-created Config may take: one
// nothing controls that the legacy Secret it stands for recorded as its own output, that is
// not older than that Secret and was created before the upgrade. objects-reference is written
// by whoever may write the Secret, so an object that was there before the config, or came
// after the upgrade, is never taken over by name (legacyconfig.LegacyOutputAdoptable). What an
// operator vouched for is adopted by migration itself, not here.
func adoptableLegacyOutput(existing, desired client.Object, legacyOutputs []corev1.ObjectReference, legacySecret *corev1.Secret, cutoff time.Time) bool {
	if metav1.GetControllerOf(existing) != nil || legacySecret == nil || !legacyconfig.LegacyOutputAdoptable(legacySecret, existing, cutoff, false) {
		return false
	}
	gvk := desired.GetObjectKind().GroupVersionKind()
	for _, ref := range legacyOutputs {
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err == nil && gv.Group == gvk.Group && ref.Kind == gvk.Kind && ref.Namespace == desired.GetNamespace() && ref.Name == desired.GetName() {
			return true
		}
	}
	return false
}

// mergeMeta layers desired keys over existing ones, leaving keys the caller does
// not set untouched.
func mergeMeta(existing, desired map[string]string) map[string]string {
	if len(desired) == 0 {
		return existing
	}
	if existing == nil {
		existing = map[string]string{}
	}
	for key, value := range desired {
		existing[key] = value
	}
	return existing
}

// annotationOutputOf names the Config, as <namespace>/<name>, that a cluster-scoped output
// belongs to. A namespaced owner reference on a cluster-scoped object is one the garbage
// collector cannot resolve, so the mark stands in for it.
const annotationOutputOf = "config.oam.dev/output-of"

// applyOutputs applies the template.outputs objects. A namespaced one is owned by the Config,
// for GC on delete; a cluster-scoped one, which only a Config in vela-system has, is marked with
// annotationOutputOf and outlives the Config, so a Config of the same name takes it back.
func (r *Reconciler) applyOutputs(ctx context.Context, cfg *configv1alpha1.Config, outputs []*unstructured.Unstructured, legacyOutputs []corev1.ObjectReference, legacySecret *corev1.Secret, cutoff time.Time) error {
	outputOf := cfg.Namespace + "/" + cfg.Name
	for _, obj := range outputs {
		gvk := obj.GroupVersionKind()
		mapping, err := r.RESTMapper().RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			return fmt.Errorf("output object %s %s: the kind is not served by the cluster: %w", gvk.Kind, obj.GetName(), err)
		}
		clusterScoped := mapping.Scope.Name() != meta.RESTScopeNameNamespace
		if clusterScoped {
			obj.SetAnnotations(mergeMeta(obj.GetAnnotations(), map[string]string{annotationOutputOf: outputOf}))
		} else if err := controllerutil.SetControllerReference(cfg, obj, r.Scheme); err != nil {
			return fmt.Errorf("failed to set owner reference on output object %s %s: %w", obj.GetKind(), obj.GetName(), err)
		}
		mustBeOwnedByConfig := apply.MakeCustomApplyOption(func(existing, _ client.Object) error {
			if existing == nil || existing.GetUID() == "" {
				return nil
			}
			owned := metav1.IsControlledBy(existing, cfg)
			if clusterScoped {
				owned = existing.GetAnnotations()[annotationOutputOf] == outputOf
			}
			if !owned && !adoptableLegacyOutput(existing, obj, legacyOutputs, legacySecret, cutoff) {
				return fmt.Errorf("object %s %s already exists and is not owned by this Config", obj.GetKind(), objectName(obj))
			}
			return nil
		})
		if err := r.applicator.Apply(ctx, obj, apply.DisableUpdateAnnotation(), apply.Quiet(), mustBeOwnedByConfig); err != nil {
			return fmt.Errorf("failed to apply output object %s %s: %w", obj.GetKind(), objectName(obj), err)
		}
	}
	return nil
}

// objectName is <namespace>/<name>, or the name alone for a cluster-scoped object.
func objectName(obj client.Object) string {
	if obj.GetNamespace() == "" {
		return obj.GetName()
	}
	return obj.GetNamespace() + "/" + obj.GetName()
}

// upgradeEvidence reads the upgrade's date and record for legacy adoption
// (legacyconfig.ReadUpgradeEvidence). It is read per reconcile of a migration-created Config,
// which is rare; none when it cannot be read, which adopts nothing here.
func (r *Reconciler) upgradeEvidence(ctx context.Context) legacyconfig.UpgradeEvidence {
	var reader client.Reader = r.Client
	if r.apiReader != nil {
		reader = r.apiReader
	}
	evidence, err := legacyconfig.ReadUpgradeEvidence(ctx, reader)
	if err != nil {
		klog.InfoS("the config upgrade evidence cannot be read; legacy outputs are not adopted here", "err", err)
		return legacyconfig.UpgradeEvidence{}
	}
	return evidence
}

// errorRetryInterval is how long a Config stays in Error before it is rendered again.
// Some of its errors are about things outside it that nothing watches: an output object of
// the same name that someone else owns, of a kind the controller has no watch for. (A
// foreign Secret of the Config's name is watched, see findConfigsForSecret.)
// Without a retry the Config sat in Error until the informer resync, and a workflow step
// restarted after the obstacle was cleared read that stale Error and failed again. One
// Get and a render every half minute is the price. The suite shortens it.
var errorRetryInterval = 30 * time.Second

// markError records a reconcile failure on the status without propagating the
// error to the controller, so spec-level errors don't hot-loop; the Config is rendered
// again after errorRetryInterval. A write conflict is not the Config's error: someone
// else wrote the object between this reconcile's cached read and its write (the
// migration library's owner-reference patch on the Secret it adopts lands this way), so
// the Config is left as it is and read again shortly. Reporting it showed an Error phase
// that was never final.
func (r *Reconciler) markError(ctx context.Context, cfg *configv1alpha1.Config, err error) (ctrl.Result, error) {
	if apierrors.IsConflict(err) {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	cfg.Status.Phase = configv1alpha1.ConfigPhaseError
	cfg.Status.SetConditions(condition.ReconcileError(err))
	if uerr := r.UpdateStatus(ctx, cfg); uerr != nil {
		return ctrl.Result{}, uerr
	}
	return ctrl.Result{RequeueAfter: errorRetryInterval}, nil
}

// UpdateStatus updates Config's Status with retry.RetryOnConflict
func (r *Reconciler) UpdateStatus(ctx context.Context, cfg *configv1alpha1.Config, opts ...client.SubResourceUpdateOption) error {
	status := cfg.DeepCopy().Status
	return retry.RetryOnConflict(retry.DefaultBackoff, func() (err error) {
		if err = r.Get(ctx, client.ObjectKey{Namespace: cfg.Namespace, Name: cfg.Name}, cfg); err != nil {
			return
		}
		cfg.Status = status
		return r.Status().Update(ctx, cfg, opts...)
	})
}

// findConfigsForTemplate re-triggers Configs when their ConfigTemplate's status changes.
func (r *Reconciler) findConfigsForTemplate(ctx context.Context, obj client.Object) []reconcile.Request {
	ct, ok := obj.(*configv1alpha1.ConfigTemplate)
	if !ok {
		return nil
	}
	var list configv1alpha1.ConfigList
	if err := r.List(ctx, &list); err != nil {
		klog.ErrorS(err, "failed to list Configs for ConfigTemplate watch", "configTemplate", klog.KObj(ct))
		return nil
	}
	var requests []reconcile.Request
	for i := range list.Items {
		cfg := &list.Items[i]
		ref := cfg.Spec.TemplateRef
		if ref == nil || ref.Name != ct.Name {
			continue
		}
		if legacyconfig.TemplateRefNamespace(ref) != ct.Namespace {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cfg)})
	}
	return requests
}

// findConfigsForSecret re-triggers Configs when their spec.propertiesFrom Secret changes,
// and the Configs with a nacos block when a Nacos endpoint config Secret does.
func (r *Reconciler) findConfigsForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	secret, ok := obj.(*corev1.Secret)
	if !ok {
		return nil
	}
	requests := r.findConfigsForEndpoint(ctx, secret)
	var list configv1alpha1.ConfigList
	if err := r.List(ctx, &list, client.InNamespace(secret.Namespace)); err != nil {
		klog.ErrorS(err, "failed to list Configs for Secret watch", "secret", klog.KObj(secret))
		return requests
	}
	for i := range list.Items {
		cfg := &list.Items[i]
		// The Config reads it as properties, or it is the Config's own output Secret: one of
		// that name that someone else owns blocks the render, and its deletion is the event
		// the Config is waiting for.
		if ref := cfg.Spec.PropertiesFrom; (ref != nil && ref.SecretRef.Name == secret.Name) || cfg.Name == secret.Name {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cfg)})
		}
	}
	return requests
}

// findConfigsForLegacyTemplateConfigMap re-triggers Configs when their legacy template ConfigMap changes.
func (r *Reconciler) findConfigsForLegacyTemplateConfigMap(ctx context.Context, obj client.Object) []reconcile.Request {
	cm, ok := obj.(*corev1.ConfigMap)
	if !ok || !strings.HasPrefix(cm.Name, legacyconfig.TemplateConfigMapNamePrefix) {
		return nil
	}
	name := strings.TrimPrefix(cm.Name, legacyconfig.TemplateConfigMapNamePrefix)
	var list configv1alpha1.ConfigList
	if err := r.List(ctx, &list); err != nil {
		klog.ErrorS(err, "failed to list Configs for legacy template ConfigMap watch", "configMap", klog.KObj(cm))
		return nil
	}
	var requests []reconcile.Request
	for i := range list.Items {
		cfg := &list.Items[i]
		ref := cfg.Spec.TemplateRef
		if ref == nil || ref.Name != name {
			continue
		}
		if legacyconfig.TemplateRefNamespace(ref) != cm.Namespace {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cfg)})
	}
	return requests
}

// sourceCacheConfig reports a Config that declares a SourceDefinition's cache entry: the
// SourceDefinition label together with spec.propertiesFrom naming the Secret of the
// Config's own name, which is the shape the source cache store writes. The store writes
// that Secret, its owner reference and its marks itself, so there is nothing here to
// render. Its deletion takes the Secret through that owner reference, and the cache's own
// GC collects both. An ordinary Config writes the Secret of its own name, so it never
// reads its properties from it.
func sourceCacheConfig(obj client.Object) bool {
	cfg, ok := obj.(*configv1alpha1.Config)
	if !ok || cfg.Labels[apitypes.LabelSourceDefinitionName] == "" {
		return false
	}
	return cfg.Spec.PropertiesFrom != nil && cfg.Spec.PropertiesFrom.SecretRef.Name == cfg.Name
}

// SetupWithManager will setup with event recorder
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.record = event.NewAPIRecorder(mgr.GetEventRecorderFor("Config")).
		WithAnnotations("controller", "Config")
	if r.applicator == nil {
		r.applicator = apply.NewAPIApplicator(mgr.GetClient())
	}
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &configv1alpha1.Config{}, nacosEndpointIndex, nacosEndpointIndexValue); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: r.concurrentReconciles,
		}).
		For(&configv1alpha1.Config{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			return !sourceCacheConfig(obj)
		}))).
		Owns(&corev1.Secret{}).
		Watches(
			&configv1alpha1.ConfigTemplate{},
			ctrlHandler.EnqueueRequestsFromMapFunc(r.findConfigsForTemplate)).
		Watches(
			&corev1.Secret{},
			ctrlHandler.EnqueueRequestsFromMapFunc(r.findConfigsForSecret)).
		Watches(
			&corev1.ConfigMap{},
			ctrlHandler.EnqueueRequestsFromMapFunc(r.findConfigsForLegacyTemplateConfigMap)).
		Complete(r)
}

// Setup adds a controller that reconciles Config.
func Setup(mgr ctrl.Manager, args oamctrl.Args) error {
	r := Reconciler{
		Client:               mgr.GetClient(),
		apiReader:            mgr.GetAPIReader(),
		Scheme:               mgr.GetScheme(),
		concurrentReconciles: args.ConcurrentReconciles,
		applicator:           apply.NewAPIApplicator(mgr.GetClient()),
	}
	return r.SetupWithManager(mgr)
}
