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
	"errors"
	"fmt"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/accessrules"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// ConfigAccess is the answer to "may an Application in one namespace act on configs in
// another". A nil Review is yes without a user: the same namespace, or a read of a shared system
// config. Otherwise the answer is the Application's user's, through Review, with Reason as the
// denial. Workflow steps and sources run as the controller, so with no user to ask a review is
// a refusal.
type ConfigAccess struct {
	Review *authorizationv1.ResourceAttributes
	Reason string
}

// AccessToConfig answers for verb (get, list, create or delete) on the config name in namespace,
// from an Application in fromNamespace. sharedSystemConfig says the configs read are shared
// system configs (SharedSystemConfig), which any namespace may read but not write.
func AccessToConfig(verb, namespace, name, fromNamespace string, sharedSystemConfig bool) ConfigAccess {
	if namespace == fromNamespace {
		return ConfigAccess{}
	}
	read := verb == "get" || verb == "list"
	if read && sharedSystemConfig && namespace == apitypes.DefaultKubeVelaNS {
		return ConfigAccess{}
	}
	target := fmt.Sprintf("config %s/%s", namespace, name)
	if name == "" {
		target = "configs in namespace " + namespace
	}
	return ConfigAccess{
		Review: &authorizationv1.ResourceAttributes{
			Verb:      verb,
			Group:     configv1alpha1.Group,
			Version:   configv1alpha1.Version,
			Resource:  "configs",
			Namespace: namespace,
			Name:      name,
		},
		Reason: fmt.Sprintf("%s is outside the application's namespace %s: it may %s it only if its user can (grant %s on configs.%s in namespace %s)",
			target, fromNamespace, verb, verb, configv1alpha1.Group, namespace),
	}
}

// SharedSystemConfig reports whether the config name in the system namespace was made from a
// system-scoped template, as platform configs are, which makes it readable from any namespace.
func SharedSystemConfig(ctx context.Context, cli client.Client, name string) (bool, error) {
	ref, found, _, err := configTemplateRef(ctx, cli, client.ObjectKey{Namespace: apitypes.DefaultKubeVelaNS, Name: name})
	if err != nil {
		return false, err
	}
	if !found || ref == nil {
		return false, nil
	}
	tmpl, _, err := TemplateScopeOf(ctx, cli, ref)
	if errors.Is(err, ErrTemplateNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return tmpl.EffectiveScope() == configv1alpha1.ConfigTemplateScopeSystem, nil
}

// AllowConfigAccess applies AccessToConfig for a workflow step or source acting, as the
// controller, on configs in namespace for an Application in fromNamespace: allowed in that
// namespace, for a read of shared system configs, for a read an access rule shares (a
// namespace-sharing or namespace-access Config), or with a named user in ctx (the
// AuthenticateApplication gate on) when that user may do the same there. name is empty for a
// list, which names the template whose configs it reads.
func AllowConfigAccess(ctx context.Context, cli client.Client, verb, namespace, name, template, fromNamespace string) error {
	if namespace == fromNamespace {
		return nil
	}
	asController := auth.ContextClearUserInfo(ctx)
	shared := false
	if (verb == "get" || verb == "list") && namespace == apitypes.DefaultKubeVelaNS && cli != nil {
		var err error
		if shared, err = sharedSystemConfigs(asController, cli, name, template); err != nil {
			return err
		}
	}
	access := AccessToConfig(verb, namespace, name, fromNamespace, shared)
	if access.Review == nil {
		return nil
	}
	if (verb == "get" || verb == "list") && cli != nil {
		ruled, err := sharedByRule(asController, cli, namespace, name, template, fromNamespace)
		if err != nil {
			return err
		}
		if ruled {
			return nil
		}
		access.Reason += fmt.Sprintf("; or namespace %s can share it with a namespace-sharing Config (configs)", namespace)
	}
	if cli != nil && !KindServed(cli.RESTMapper(), configv1alpha1.ConfigGroupVersionKind) {
		// With no Config kind a config is a legacy Secret, so the user is asked about Secrets.
		access = legacyAccess(access, verb, namespace, fromNamespace)
	}
	// With the gate off the controller acts as itself and the user is only the Application's own
	// annotation, so there is no user to ask about.
	user, named := auth.NamedUserFrom(ctx)
	if !named || !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		return fmt.Errorf("%s; this application runs with no user to ask for (the %s feature gate is off)", access.Reason, features.AuthenticateApplication)
	}
	allowed, err := auth.UserCan(asController, cli, auth.UserInfoOf(user), *access.Review)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%s; %s may not", access.Reason, user.GetName())
	}
	return nil
}

// ReadableConfigs returns those of names, configs listed in namespace, that a
// workflow step or source for an Application in fromNamespace may read one by
// one. A list is allowed by template, and a config of a shared template may
// still be one no rule shares: its properties come from a Secret, or it was
// made from a template of the same name in namespace. A config that cannot be
// checked is left out.
func ReadableConfigs(ctx context.Context, cli client.Client, namespace, fromNamespace string, names []string) []string {
	if namespace == fromNamespace {
		return names
	}
	out := []string{}
	for _, name := range names {
		if AllowConfigAccess(ctx, cli, "get", namespace, name, "", fromNamespace) == nil {
			out = append(out, name)
		}
	}
	return out
}

// legacyAccess turns a review of Configs into the same review of the Secrets legacy configs are.
func legacyAccess(access ConfigAccess, verb, namespace, fromNamespace string) ConfigAccess {
	review := *access.Review
	review.Group, review.Version, review.Resource = "", "v1", "secrets"
	target := fmt.Sprintf("config %s/%s", namespace, review.Name)
	if review.Name == "" {
		target = "configs in namespace " + namespace
	}
	return ConfigAccess{
		Review: &review,
		Reason: fmt.Sprintf("%s is outside the application's namespace %s: it may %s it only if its user can (grant %s on secrets in namespace %s)",
			target, fromNamespace, verb, verb, namespace),
	}
}

// sharedSystemConfigs reports whether a read in the system namespace is of shared system
// configs: the named config, or for a list every config of the template.
func sharedSystemConfigs(ctx context.Context, cli client.Client, name, template string) (bool, error) {
	if name != "" {
		return SharedSystemConfig(ctx, cli, name)
	}
	tmpl, _, err := TemplateScopeOf(ctx, cli, &configv1alpha1.ConfigTemplateReference{Name: ParseTemplateRef(template).Name})
	if errors.Is(err, ErrTemplateNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return tmpl.EffectiveScope() == configv1alpha1.ConfigTemplateScopeSystem, nil
}

// sharedByRule reports whether an access rule lets fromNamespace read the config name in
// namespace, or for a list every config of template there. Configs of a sensitive template,
// and Configs whose properties come from a Secret, are never shared by a rule.
func sharedByRule(ctx context.Context, cli client.Client, namespace, name, template, fromNamespace string) (bool, error) {
	if accessrules.Default == nil {
		return false, nil
	}
	parsed := ParseTemplateRef(template)
	ref := &configv1alpha1.ConfigTemplateReference{Name: parsed.Name, Namespace: parsed.Namespace}
	if name != "" {
		var found, fromSecret bool
		var err error
		if ref, found, fromSecret, err = configTemplateRef(ctx, cli, client.ObjectKey{Namespace: namespace, Name: name}); err != nil || !found || fromSecret || ref == nil {
			return false, err
		}
	}
	tmpl, _, err := TemplateScopeOf(ctx, cli, ref)
	if errors.Is(err, ErrTemplateNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if tmpl.Sensitive {
		return false, nil
	}
	consumer, err := renderscope.DefaultGrants.Namespace(ctx, fromNamespace)
	if err != nil {
		return false, err
	}
	target, err := renderscope.DefaultGrants.Namespace(ctx, namespace)
	if err != nil {
		return false, err
	}
	// A rule's templates are the shipped ones in vela-system; a template of
	// the same name elsewhere is a different template.
	templateName := ""
	if TemplateRefNamespace(ref) == oam.SystemDefinitionNamespace {
		templateName = ref.Name
	}
	return accessrules.Default.ConfigRead(ctx, consumer, target, templateName, name), nil
}

// configTemplateRef returns the template the config at key was made from: a Config CR's
// templateRef, or for a Secret in the config catalog its config.oam.dev/type label and
// config.oam.dev/template-namespace annotation. fromSecret is set for a
// Config whose properties come from a Secret, or a Secret marked sensitive.
func configTemplateRef(ctx context.Context, cli client.Client, key client.ObjectKey) (ref *configv1alpha1.ConfigTemplateReference, found, fromSecret bool, err error) {
	var cfg configv1alpha1.Config
	switch err := cli.Get(ctx, key, &cfg); {
	case err == nil:
		return cfg.Spec.TemplateRef, true, cfg.Spec.PropertiesFrom != nil, nil
	case apierrors.IsNotFound(err), IsCRDTypeMissing(err):
	default:
		return nil, false, false, err
	}
	var secret corev1.Secret
	if err := cli.Get(ctx, key, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, false, false, nil
		}
		return nil, false, false, err
	}
	t := secret.Labels[apitypes.LabelConfigType]
	if t == "" || secret.Labels[apitypes.LabelConfigCatalog] != apitypes.VelaCoreConfig {
		return nil, false, false, nil
	}
	return &configv1alpha1.ConfigTemplateReference{Name: t, Namespace: secret.Annotations[apitypes.AnnotationConfigTemplateNamespace]}, true,
		secret.Annotations[apitypes.AnnotationConfigSensitive] == SensitiveAnnotationValue, nil
}
