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
// Package reader implements the reads of `vela/config` over pkg/config. It
// sits apart from the provider because pkg/config reaches back into
// pkg/cue/cuex, which imports the provider; nothing on that path imports this
// package.
package reader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kubevela/pkg/util/singleton"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/config"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/configread"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	velaconfigreader "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig/reader"
	"github.com/oam-dev/kubevela/pkg/features"
)

// Reader reads the hub's Configs and ConfigTemplates, the legacy ones kept in
// Secrets and ConfigMaps included.
type Reader struct {
	// Client is the cluster they are read from; nil is the process's.
	Client client.Client
}

var _ configread.Reader = Reader{}

func (r Reader) client() client.Client {
	if r.Client != nil {
		return r.Client
	}
	return singleton.KubeClient.Get()
}

// Get reads one Config. A Config object decides the phase; a legacy config, a
// Secret and nothing else, is Available.
func (r Reader) Get(ctx context.Context, in configread.GetVars) (*configread.GetResult, error) {
	cli := r.client()
	if err := velaconfigreader.Allow(ctx, cli, "get", in.Namespace, in.Name, ""); err != nil {
		return nil, err
	}
	key := client.ObjectKey{Namespace: in.Namespace, Name: in.Name}
	var out *configread.GetResult
	cr := &configv1alpha1.Config{}
	switch exists, err := config.ObjectExists(ctx, cli, key, cr); {
	case err != nil:
		return nil, err
	case exists && ofSource(cr):
		return nil, nil
	case exists:
		sensitive, err := sensitiveConfig(ctx, cli, cr)
		if err != nil {
			return nil, err
		}
		if sensitive {
			return nil, config.ErrSensitiveConfig
		}
		out = &configread.GetResult{Summary: summaryOf(cr), Found: true}
		if out.Phase == configread.PhaseError {
			out.Message = cr.Status.GetCondition(condition.TypeSynced).Message
		}
		if out.Phase != configread.PhaseAvailable {
			return out, nil
		}
	}
	secret := &corev1.Secret{}
	exists, err := config.ObjectExists(ctx, cli, key, secret)
	if err != nil {
		return nil, err
	}
	if !exists || !isConfig(secret) {
		if out != nil {
			// Its Secret has gone since the controller rendered it.
			out.Phase = configread.PhasePending
		}
		return out, nil
	}
	read, err := velaconfigreader.Read(ctx, cli, in.Namespace, in.Name)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = &configread.GetResult{Summary: summaryOfSecret(secret), Found: true}
	}
	out.Properties, out.Output, out.Outputs = read.Properties, &read.Output, read.Outputs
	return out, nil
}

// List reads the Configs of a namespace, and the legacy configs beside them.
func (r Reader) List(ctx context.Context, in configread.ListVars) ([]configread.ListItem, error) {
	cli := r.client()
	var of *velaconfig.TemplateRef
	shared := ""
	if in.Template != "" {
		ref := config.ParseTemplateRef(in.Template)
		of = &velaconfig.TemplateRef{Name: ref.Name, Namespace: ref.Namespace}
		// Only a template in vela-system can be system-scoped, which is what
		// lets every namespace read its configs there.
		if ref.Namespace == types.DefaultKubeVelaNS {
			shared = ref.Name
		}
	}
	if err := velaconfigreader.Allow(ctx, cli, "list", in.Namespace, "", shared); err != nil {
		return nil, err
	}
	secrets := &corev1.SecretList{}
	if err := list(ctx, cli, secrets, in.Namespace, types.LabelConfigCatalog, types.VelaCoreConfig); err != nil {
		return nil, err
	}
	bySecret := map[string]*corev1.Secret{}
	for i := range secrets.Items {
		bySecret[secrets.Items[i].Name] = &secrets.Items[i]
	}
	var out []configread.ListItem
	add := func(item configread.ListItem) {
		if of == nil || item.Template == *of {
			out = append(out, item)
		}
	}
	crs := &configv1alpha1.ConfigList{}
	if err := list(ctx, cli, crs, in.Namespace, "", ""); err != nil && !apierrors.IsNotFound(err) && !config.IsCRDTypeMissing(err) {
		return nil, err
	}
	// Most Configs of a namespace share a few templates.
	sensitive := map[configv1alpha1.ConfigTemplateReference]bool{}
	for i := range crs.Items {
		cr := &crs.Items[i]
		secret := bySecret[cr.Name]
		delete(bySecret, cr.Name)
		item := configread.ListItem{Summary: summaryOf(cr)}
		var ref configv1alpha1.ConfigTemplateReference
		if cr.Spec.TemplateRef != nil {
			ref = *cr.Spec.TemplateRef
		}
		known := false
		if item.Sensitive, known = sensitive[ref]; !known || cr.Spec.PropertiesFrom != nil {
			var err error
			if item.Sensitive, err = sensitiveConfig(ctx, cli, cr); err != nil {
				return nil, err
			}
			if cr.Spec.PropertiesFrom == nil {
				sensitive[ref] = item.Sensitive
			}
		}
		if item.Phase == configread.PhaseAvailable && secret == nil {
			item.Phase = configread.PhasePending
		}
		if item.Phase == configread.PhaseAvailable {
			if err := addProperties(&item, secret); err != nil {
				return nil, err
			}
		}
		add(item)
	}
	for _, secret := range bySecret {
		item := configread.ListItem{Summary: summaryOfSecret(secret)}
		if err := addProperties(&item, secret); err != nil {
			return nil, err
		}
		add(item)
	}
	return out, tooMany(len(out), in.Namespace)
}

// Template reads one ConfigTemplate, or the legacy one of that name.
func (r Reader) Template(ctx context.Context, in configread.GetVars) (*configread.TemplateResult, error) {
	cli := r.client()
	key := client.ObjectKey{Namespace: in.Namespace, Name: in.Name}
	cr := &configv1alpha1.ConfigTemplate{}
	exists, err := config.ObjectExists(ctx, cli, key, cr)
	if err != nil {
		return nil, err
	}
	if exists && ofSource(cr) {
		return nil, nil
	}
	if exists {
		out := &configread.TemplateResult{Template: templateOf(cr), Found: true}
		if err := allowTemplate(ctx, cli, out.Template, out.Scope); err != nil {
			return nil, err
		}
		if out.Phase == configread.PhaseError {
			out.Message = cr.Status.GetCondition(condition.TypeSynced).Message
		}
		if cr.Status.Schema != nil && out.Phase == configread.PhaseAvailable {
			if err := json.Unmarshal(cr.Status.Schema.Raw, &out.Schema); err != nil {
				return nil, fmt.Errorf("the schema of config template %s: %w", key, err)
			}
		}
		return out, nil
	}
	cm := &corev1.ConfigMap{}
	key.Name = config.TemplateConfigMapNamePrefix + in.Name
	if exists, err = config.ObjectExists(ctx, cli, key, cm); err != nil {
		return nil, err
	}
	if !exists {
		// Held to the rule of a namespace-scoped template, so that a refusal
		// says nothing of what another namespace has.
		if in.Namespace == types.DefaultKubeVelaNS {
			return nil, nil
		}
		return nil, allowTemplate(ctx, cli, configread.Template{Name: in.Name, Namespace: in.Namespace}, "")
	}
	out := &configread.TemplateResult{Template: templateOfConfigMap(cm), Found: true}
	if err := allowTemplate(ctx, cli, out.Template, out.Scope); err != nil {
		return nil, err
	}
	if s := cm.Data[config.SaveSchemaKey]; s != "" {
		if err := yaml.Unmarshal([]byte(s), &out.Schema); err != nil {
			return nil, fmt.Errorf("the schema of config template %s/%s: %w", in.Namespace, in.Name, err)
		}
	}
	return out, nil
}

// Templates reads the ConfigTemplates of a namespace, and the legacy ones
// beside them.
func (r Reader) Templates(ctx context.Context, in configread.TemplatesVars) ([]configread.Template, error) {
	cli := r.client()
	all, err := mayListTemplates(ctx, cli, in.Namespace)
	if err != nil {
		return nil, err
	}
	if !all && in.Namespace != types.DefaultKubeVelaNS {
		return nil, fmt.Errorf("the config templates of namespace %s are outside the application's: it may list them only if its user can (grant list on configtemplates.%s in namespace %s)",
			in.Namespace, configv1alpha1.Group, in.Namespace)
	}
	var out []configread.Template
	add := func(t configread.Template) {
		if all || t.Scope == string(configv1alpha1.ConfigTemplateScopeSystem) {
			out = append(out, t)
		}
	}
	found := map[string]bool{}
	crs := &configv1alpha1.ConfigTemplateList{}
	if err := list(ctx, cli, crs, in.Namespace, "", ""); err != nil && !apierrors.IsNotFound(err) && !config.IsCRDTypeMissing(err) {
		return nil, err
	}
	for i := range crs.Items {
		found[crs.Items[i].Name] = true
		add(templateOf(&crs.Items[i]))
	}
	cms := &corev1.ConfigMapList{}
	if err := list(ctx, cli, cms, in.Namespace, types.LabelConfigCatalog, types.VelaCoreConfig); err != nil {
		return nil, err
	}
	for i := range cms.Items {
		if !strings.HasPrefix(cms.Items[i].Name, config.TemplateConfigMapNamePrefix) {
			continue
		}
		if t := templateOfConfigMap(&cms.Items[i]); !found[t.Name] {
			add(t)
		}
	}
	return out, tooMany(len(out), in.Namespace)
}

// list reads the objects of a namespace carrying label=value, if a label is
// given, leaving out what SourceDefinitions keep: their cached results are
// labelled as configs, and their generated templates are ConfigTemplates. A
// result of more than MaxListItems is refused, not cut short.
func list(ctx context.Context, cli client.Client, l client.ObjectList, namespace, label, value string) error {
	selector := labels.NewSelector()
	ours, err := labels.NewRequirement(types.LabelSourceDefinitionName, selection.DoesNotExist, nil)
	if err != nil {
		return err
	}
	selector = selector.Add(*ours)
	if label != "" {
		req, err := labels.NewRequirement(label, selection.Equals, []string{value})
		if err != nil {
			return err
		}
		selector = selector.Add(*req)
	}
	if err := cli.List(ctx, l, client.InNamespace(namespace), client.MatchingLabelsSelector{Selector: selector},
		client.Limit(int64(configread.MaxListItems))); err != nil {
		return err
	}
	if l.GetContinue() != "" {
		return tooMany(configread.MaxListItems+1, namespace)
	}
	return nil
}

func tooMany(n int, namespace string) error {
	if n > configread.MaxListItems {
		return fmt.Errorf("namespace %s has more than %d, the most one call may return", namespace, configread.MaxListItems)
	}
	return nil
}

// ofSource reports whether a SourceDefinition keeps the object: a cached
// result, or a template generated for one.
func ofSource(o client.Object) bool {
	return o.GetLabels()[types.LabelSourceDefinitionName] != ""
}

// isConfig tells a config's Secret from any other, a source's cached result
// among them.
func isConfig(s *corev1.Secret) bool {
	return s.Labels[types.LabelConfigCatalog] == types.VelaCoreConfig && !ofSource(s)
}

// sensitiveConfig reports whether a Config's properties may not be read back.
// It asks the Config and its template, so the answer is there before the
// Secret is.
func sensitiveConfig(ctx context.Context, cli client.Client, cr *configv1alpha1.Config) (bool, error) {
	if cr.Spec.PropertiesFrom != nil {
		return true, nil
	}
	if cr.Spec.TemplateRef == nil {
		return false, nil
	}
	tmpl, _, err := config.TemplateScopeOf(ctx, cli, cr.Spec.TemplateRef)
	if errors.Is(err, config.ErrTemplateNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return tmpl.Sensitive, nil
}

// addProperties gives item what its Secret holds, unless either says it is
// sensitive.
func addProperties(item *configread.ListItem, secret *corev1.Secret) error {
	item.Sensitive = item.Sensitive || config.SecretSensitive(secret)
	if item.Sensitive || len(secret.Data[config.SaveInputPropertiesKey]) == 0 {
		return nil
	}
	props, err := config.SecretInputProperties(secret)
	item.Properties = props
	return err
}

func summaryOf(cr *configv1alpha1.Config) configread.Summary {
	s := configread.Summary{
		Name: cr.Name, Namespace: cr.Namespace, Alias: cr.Spec.Alias, Description: cr.Spec.Description,
		Phase: phaseOf(string(cr.Status.Phase)),
	}
	if cr.Status.ObservedGeneration != 0 && cr.Status.ObservedGeneration != cr.Generation {
		s.Phase = configread.PhasePending
	}
	if ref := cr.Spec.TemplateRef; ref != nil {
		s.Template = velaconfig.TemplateRef{Name: ref.Name, Namespace: config.TemplateRefNamespace(ref)}
	}
	return s
}

func summaryOfSecret(secret *corev1.Secret) configread.Summary {
	s := configread.Summary{
		Name: secret.Name, Namespace: secret.Namespace, Phase: configread.PhaseAvailable,
		Alias: secret.Annotations[types.AnnotationConfigAlias], Description: secret.Annotations[types.AnnotationConfigDescription],
	}
	if t := secret.Labels[types.LabelConfigType]; t != "" {
		s.Template = velaconfig.TemplateRef{Name: t, Namespace: config.TemplateRefNamespace(
			&configv1alpha1.ConfigTemplateReference{Namespace: secret.Annotations[types.AnnotationConfigTemplateNamespace]})}
	}
	return s
}

func templateOf(cr *configv1alpha1.ConfigTemplate) configread.Template {
	scope := (&config.ResolvedTemplate{Namespace: cr.Namespace, Scope: string(cr.Spec.Scope)}).EffectiveScope()
	return configread.Template{
		Name: cr.Name, Namespace: cr.Namespace, Alias: cr.Spec.Alias, Description: cr.Spec.Description,
		Scope: string(scope), Sensitive: cr.Spec.Sensitive, Phase: phaseOf(string(cr.Status.Phase)),
	}
}

func templateOfConfigMap(cm *corev1.ConfigMap) configread.Template {
	return configread.Template{
		Name: strings.TrimPrefix(cm.Name, config.TemplateConfigMapNamePrefix), Namespace: cm.Namespace,
		Alias: cm.Annotations[types.AnnotationConfigAlias], Description: cm.Annotations[types.AnnotationConfigDescription],
		Scope:     string(config.LegacyTemplateScope(cm.Namespace)),
		Sensitive: cm.Annotations[types.AnnotationConfigSensitive] == config.SensitiveAnnotationValue,
		Phase:     configread.PhaseAvailable,
	}
}

func phaseOf(phase string) string {
	if phase == "" {
		return configread.PhasePending
	}
	return phase
}

// allowTemplate holds a read of one template to who may use it: a Config in
// the Application's namespace (config.AccessToTemplate).
func allowTemplate(ctx context.Context, cli client.Client, t configread.Template, scope string) error {
	consumer, ok := velaconfig.ConsumerNamespaceFrom(ctx)
	if !ok {
		return nil
	}
	access := config.AccessToTemplate(&config.ResolvedTemplate{Name: t.Name, Namespace: t.Namespace, Scope: scope}, consumer)
	if access.Review == nil {
		return nil
	}
	user, named := auth.NamedUserFrom(velaconfigreader.WithConsumer(ctx))
	if !named || !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		return fmt.Errorf("%s; this application runs with no user to ask for (the %s feature gate is off)", access.Reason, features.AuthenticateApplication)
	}
	allowed, err := auth.UserCan(auth.ContextClearUserInfo(ctx), cli, auth.UserInfoOf(user), *access.Review)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%s; %s may not", access.Reason, user.GetName())
	}
	return nil
}

// mayListTemplates reports whether the Application may read every template of
// namespace: its own, or one whose templates its user may list.
func mayListTemplates(ctx context.Context, cli client.Client, namespace string) (bool, error) {
	consumer, ok := velaconfig.ConsumerNamespaceFrom(ctx)
	if !ok || consumer == namespace {
		return true, nil
	}
	user, named := auth.NamedUserFrom(velaconfigreader.WithConsumer(ctx))
	if !named || !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		return false, nil
	}
	review := *config.AccessToTemplate(&config.ResolvedTemplate{Namespace: namespace}, "").Review
	review.Verb = "list"
	return auth.UserCan(auth.ContextClearUserInfo(ctx), cli, auth.UserInfoOf(user), review)
}
