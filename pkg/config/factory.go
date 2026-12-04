/*
Copyright 2022 The KubeVela Authors.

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
	"strings"
	"time"

	"cuelang.org/go/cue"
	"github.com/getkin/kin-openapi/openapi3"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	pkgtypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"

	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	icontext "github.com/oam-dev/kubevela/pkg/config/context"
	"github.com/oam-dev/kubevela/pkg/config/writer"
	velacue "github.com/oam-dev/kubevela/pkg/cue"
	"github.com/oam-dev/kubevela/pkg/cue/script"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

// SaveInputPropertiesKey define the key name for saving the input properties in the secret.
const SaveInputPropertiesKey = "input-properties"

// SaveObjectReferenceKey define the key name for saving the outputs objects reference metadata in the secret.
const SaveObjectReferenceKey = "objects-reference"

// SaveExpandedWriterKey define the key name for saving the expanded writer config
const SaveExpandedWriterKey = "expanded-writer"

// SaveSchemaKey define the key name for saving the API schema
const SaveSchemaKey = "schema"

// SaveTemplateKey define the key name for saving the config-template
const SaveTemplateKey = "template"

// TemplateConfigMapNamePrefix the prefix of the configmap name.
const TemplateConfigMapNamePrefix = "config-template-"

// TemplateValidationReturns define the key name for the config-template validation returns
const TemplateValidationReturns = SaveTemplateKey + ".validation.$returns"

// TemplateOutput define the key name for the config-template output
const TemplateOutput = SaveTemplateKey + ".output"

// TemplateOutputs define the key name for the config-template outputs
const TemplateOutputs = SaveTemplateKey + ".outputs"

// ErrSensitiveConfig means this config can not be read directly.
var ErrSensitiveConfig = errors.New("the config is sensitive")

// ErrNoConfigOrTarget means the config or the target is empty.
var ErrNoConfigOrTarget = errors.New("you must specify the config name and destination to distribute")

// ErrNotFoundDistribution means the app of the distribution does not exist.
var ErrNotFoundDistribution = errors.New("the distribution does not found")

// ErrConfigExist means the config does exist.
var ErrConfigExist = errors.New("the config does exist")

// ErrConfigNotFound means the config does not exist
var ErrConfigNotFound = errors.New("the config does not exist")

// ErrTemplateNotFound means the template does not exist
var ErrTemplateNotFound = errors.New("the template does not exist")

// ErrMutuallyExclusiveProperties is returned when both spec.properties and
// spec.propertiesFrom are set on a Config. Shared by the Config controller and
// validating webhook so both enforcement points agree on one message.
var ErrMutuallyExclusiveProperties = errors.New("spec.properties and spec.propertiesFrom are mutually exclusive")

// SensitiveAnnotationValue is the AnnotationConfigSensitive value that marks a config/template sensitive.
const SensitiveAnnotationValue = "true"

// NacosEndpointAnnotationValue is the AnnotationConfigNacosEndpoint value that marks a
// config for use as a Nacos endpoint.
const NacosEndpointAnnotationValue = "true"

// ErrChangeTemplate means the template of the config can not be changed
var ErrChangeTemplate = errors.New("the template of the config can not be changed")

// ErrChangeSecretType means the secret type of the config can not be changed
var ErrChangeSecretType = errors.New("the secret type of the config can not be changed")

// NamespacedName the namespace and name model
type NamespacedName struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// Template This is the spec of the config template, parse from the cue script.
type Template struct {
	NamespacedName
	Alias       string `json:"alias,omitempty"`
	Description string `json:"description,omitempty"`
	// Scope defines the usage scope of the configuration template. Provides two options: System or Namespace
	// System: The system users could use this template, and the config secret will save in the vela-system namespace.
	// Namespace: The config secret will save in the target namespace, such as this namespace belonging to one project.
	Scope string `json:"scope"`
	// Sensitive means this config can not be read from the API or the workflow step, only support the safe way, such as Secret.
	Sensitive bool `json:"sensitive"`

	CreateTime time.Time `json:"createTime"`

	Template script.CUE `json:"template"`

	ExpandedWriter writer.ExpandedWriterConfig `json:"expandedWriter"`

	Schema *openapi3.Schema `json:"schema"`

	// Labels a caller wants on the written template, on top of the ones the
	// factory sets itself. Carried here rather than stamped onto ConfigMap by
	// the caller, so it reaches whichever object the factory writes - a
	// ConfigTemplate read back from the CRD has no ConfigMap at all.
	Labels map[string]string `json:"-"`

	// MigratedTo is the UID of the ConfigTemplate CR that adopted this legacy
	// ConfigMap, read from its config.oam.dev/migrated-to annotation. Empty for a
	// template that is a CR and for a ConfigMap migration never touched. It and
	// ControllerUID are the pieces of the stored object the list code needs; the
	// object itself is not carried, so a Template read back is safe to write again.
	MigratedTo string `json:"-"`
	// ControllerUID is the UID of the legacy ConfigMap's controller, an addon's Application
	// for an addon template; empty otherwise. TemplateStandsFor reads it with MigratedTo.
	ControllerUID string `json:"-"`

	// ConfigMap is the legacy object ParseTemplate builds for the writer; a
	// Template read from the cluster does not carry one.
	ConfigMap *v1.ConfigMap `json:"-"`
}

// Metadata users should provide this model.
type Metadata struct {
	NamespacedName
	Alias       string                 `json:"alias,omitempty"`
	Description string                 `json:"description,omitempty"`
	Properties  map[string]interface{} `json:"properties"`
}

// TemplateMetadata This is the metadata of the config template
type TemplateMetadata struct {
	Name        string `json:"name"`
	Alias       string `json:"alias,omitempty"`
	Description string `json:"description,omitempty"`
	Sensitive   bool   `json:"sensitive,omitempty"`
	Scope       string `json:"scope,omitempty"`
}

// Config this is the config model, generated from the template and properties.
type Config struct {
	Metadata
	CreateTime time.Time
	Template   Template `json:"template"`
	// Labels and Annotations a caller wants on the written config, on top of the
	// ones the factory sets itself. Carried here rather than stamped onto Secret
	// by the caller, for the reason Template.Labels is.
	Labels      map[string]string `json:"-"`
	Annotations map[string]string `json:"-"`

	// Secret this is default output way.
	Secret *v1.Secret `json:"secret"`

	// ExpandedWriterData
	ExpandedWriterData *writer.ExpandedWriterData `json:"expandedWriterData"`

	// OutputObjects this means users could define other objects.
	// This field assign value only on config render stage.
	OutputObjects map[string]*unstructured.Unstructured

	// ObjectReferences correspond OutputObjects
	ObjectReferences []v1.ObjectReference

	Targets []*ClusterTargetStatus
}

// ClusterTargetStatus merge the status of the distribution
type ClusterTargetStatus struct {
	ClusterTarget
	Status      string         `json:"status"`
	Application NamespacedName `json:"application"`
	Message     string         `json:"message"`
}

// ClusterTarget kubernetes delivery target
type ClusterTarget struct {
	ClusterName string `json:"clusterName"`
	Namespace   string `json:"namespace"`
}

// Distribution the config distribution model
type Distribution struct {
	Name        string                  `json:"name"`
	Namespace   string                  `json:"namespace"`
	CreatedTime time.Time               `json:"createdTime"`
	Configs     []*NamespacedName       `json:"configs"`
	Targets     []*ClusterTarget        `json:"targets"`
	Application pkgtypes.NamespacedName `json:"application"`
	Status      common.AppStatus        `json:"status"`
}

// CreateDistributionSpec the spec of the distribution
type CreateDistributionSpec struct {
	Configs []*NamespacedName `json:"configs"`
	Targets []*ClusterTarget  `json:"targets"`
}

// Validation the response of the validation
type Validation struct {
	Result  bool   `json:"result"`
	Message string `json:"message"`
}

// Error return the error message
func (e *Validation) Error() string {
	return fmt.Sprintf("failed to validate config: %s", e.Message)
}

// Factory handle the config
type Factory interface {
	ParseTemplate(ctx context.Context, defaultName string, content []byte) (*Template, error)
	ParseConfig(ctx context.Context, template NamespacedName, meta Metadata) (*Config, error)

	LoadTemplate(ctx context.Context, name, ns string) (*Template, error)
	CreateOrUpdateConfigTemplate(ctx context.Context, ns string, it *Template) error
	// CreateOrUpdateConfigTemplateCR writes the template as a ConfigTemplate CR.
	// CreateOrUpdateConfigTemplate remains the legacy ConfigMap writer, which the
	// CLI still selects in legacy mode.
	CreateOrUpdateConfigTemplateCR(ctx context.Context, ns string, it *Template) error
	DeleteTemplate(ctx context.Context, ns, name string) error
	// ListTemplates returns ConfigTemplate CRs and legacy ConfigMap templates,
	// one entry per name: a CR hides a legacy template of the same name.
	ListTemplates(ctx context.Context, ns, scope string) ([]*Template, error)
	// ListLegacyTemplates returns only the legacy config-template-* ConfigMaps,
	// including those a CR hides. Callers that must say where a template came
	// from, such as the CLI's merged list, use it next to the CR list.
	ListLegacyTemplates(ctx context.Context, ns, scope string) ([]*Template, error)

	ReadConfig(ctx context.Context, namespace, name string) (map[string]interface{}, error)
	GetConfig(ctx context.Context, namespace, name string, withStatus bool) (*Config, error)
	// ListConfigs returns the legacy configs only: the Secrets a Config CR materialises
	// are left out, so the CLI's merged list can add the CR rows itself with their source.
	ListConfigs(ctx context.Context, namespace, template, scope string, withStatus bool) ([]*Config, error)
	// ListAllConfigs returns every config once, legacy or CR-backed, read from its Secret
	// (the controller writes the same labels, annotations and input-properties key as the
	// legacy CLI did). For callers that want the configs, not where they came from.
	ListAllConfigs(ctx context.Context, namespace, template string) ([]*Config, error)
	// DeleteConfig removes the config whichever backend holds it: a Config CR of that
	// name is deleted (its Secret, outputs and distribution follow through owner
	// references); otherwise the legacy Secret and the objects it references are removed.
	DeleteConfig(ctx context.Context, namespace, name string) error
	CreateOrUpdateConfig(ctx context.Context, i *Config, ns string) error
	// ApplyConfigCR applies a Config CR and its companion properties Secret, if any,
	// through the factory's dispatcher: in the Application controller that is the
	// application's ResourceTracker, so the Config is garbage-collected with the app the
	// way the legacy Secret was. The objects come from BuildConfigCR. The Secret goes in
	// a dispatch of its own, before the Config: the application's dispatcher applies a
	// batch in parallel, after a dry run of the whole batch, and the Config's admission
	// webhook reads the properties Secret, which neither has created by then.
	ApplyConfigCR(ctx context.Context, cfg *configv1alpha1.Config, properties *v1.Secret) error
	IsExist(ctx context.Context, namespace, name string) (bool, error)

	CreateOrUpdateDistribution(ctx context.Context, ns, name string, ads *CreateDistributionSpec) error
	ListDistributions(ctx context.Context, ns string) ([]*Distribution, error)
	DeleteDistribution(ctx context.Context, ns, name string) error
	MergeDistributionStatus(ctx context.Context, config *Config, namespace string) error
}

// Dispatcher is a client for apply resources.
type Dispatcher func(context.Context, []*unstructured.Unstructured, []apply.ApplyOption) error

// NewConfigFactory create a config factory instance
func NewConfigFactory(cli client.Client) Factory {
	return &kubeConfigFactory{cli: cli, apiApply: defaultDispatcher(cli)}
}

// NewConfigFactoryWithDispatcher create a config factory instance with a specified dispatcher
func NewConfigFactoryWithDispatcher(cli client.Client, ds Dispatcher) Factory {
	if ds == nil {
		ds = defaultDispatcher(cli)
	}
	return &kubeConfigFactory{cli: cli, apiApply: ds}
}

func defaultDispatcher(cli client.Client) Dispatcher {
	api := apply.NewAPIApplicator(cli)
	return func(ctx context.Context, manifests []*unstructured.Unstructured, ao []apply.ApplyOption) error {
		for _, m := range manifests {
			if err := api.Apply(ctx, m, ao...); err != nil {
				return err
			}
		}
		return nil
	}
}

type kubeConfigFactory struct {
	cli      client.Client
	apiApply Dispatcher
}

// ParseTemplate parse a config template instance form the cue script
func (k *kubeConfigFactory) ParseTemplate(ctx context.Context, defaultName string, content []byte) (*Template, error) {
	cueScript := script.BuildCUEScriptWithDefaultContext(icontext.DefaultContext, content)
	value, err := cueScript.ParseToTemplateValueWithCueX(ctx)
	if err != nil {
		return nil, fmt.Errorf("the cue script is invalid:%w", err)
	}
	// Render the metadata
	tm := TemplateMetadata{}
	metadata := value.LookupPath(cue.ParsePath("metadata"))
	if !metadata.Exists() && defaultName == "" {
		return nil, fmt.Errorf("failed to lookup value: var(path=metadata) not exist")
	}
	if err := metadata.Decode(&tm); err != nil {
		return nil, fmt.Errorf("failed to decode the template metadata: %w", err)
	}
	if defaultName != "" {
		tm.Name = defaultName
	}

	templateValue := value.LookupPath(cue.ParsePath("template"))
	if !templateValue.Exists() {
		return nil, fmt.Errorf("failed to lookup value: var(path=template) not exist")
	}
	schema, err := cueScript.ParsePropertiesToSchemaWithCueX(ctx, "template")
	if err != nil {
		return nil, fmt.Errorf("the properties of the cue script is invalid:%w", err)
	}
	template := &Template{
		NamespacedName: NamespacedName{
			Name: tm.Name,
		},
		Alias:          tm.Alias,
		Description:    tm.Description,
		Scope:          tm.Scope,
		Sensitive:      tm.Sensitive,
		Template:       cueScript,
		Schema:         schema,
		ExpandedWriter: writer.ParseExpandedWriterConfig(templateValue),
	}

	var configmap v1.ConfigMap
	configmap.Name = TemplateConfigMapNamePrefix + template.Name

	configmap.Data = map[string]string{
		SaveTemplateKey: string(template.Template),
	}
	if template.Schema != nil {
		data, err := yaml.Marshal(template.Schema)
		if err != nil {
			return nil, err
		}
		configmap.Data[SaveSchemaKey] = string(data)
	}
	data, err := yaml.Marshal(template.ExpandedWriter)
	if err != nil {
		return nil, err
	}
	configmap.Data[SaveExpandedWriterKey] = string(data)
	configmap.Labels = map[string]string{
		types.LabelConfigCatalog: types.VelaCoreConfig,
		types.LabelConfigScope:   template.Scope,
	}
	configmap.Annotations = map[string]string{
		types.AnnotationConfigDescription: template.Description,
		types.AnnotationConfigAlias:       template.Alias,
		types.AnnotationConfigSensitive:   fmt.Sprintf("%t", template.Sensitive),
	}
	template.ConfigMap = &configmap

	return template, nil
}

// IsFieldNotExist check whether the error type is the field not found
func IsFieldNotExist(err error) bool {
	return strings.Contains(err.Error(), "not exist")
}

// CreateOrUpdateConfigTemplate parse and update the config template
func (k *kubeConfigFactory) CreateOrUpdateConfigTemplate(ctx context.Context, ns string, it *Template) error {
	if it == nil || it.ConfigMap == nil {
		// Only ParseTemplate builds the ConfigMap. A template read back with
		// LoadTemplate or ListTemplates carries none, so writing it here would be a
		// nil dereference; say so instead.
		return fmt.Errorf("the template has no ConfigMap to write; parse it with ParseTemplate before CreateOrUpdateConfigTemplate")
	}
	if ns != "" {
		it.ConfigMap.Namespace = ns
	}
	applyTemplateLabels(it.ConfigMap, it.Labels)
	us, err := toUnstructured(it.ConfigMap, v1.SchemeGroupVersion.WithKind("ConfigMap"))
	if err != nil {
		return err
	}
	return k.apiApply(ctx, []*unstructured.Unstructured{us}, []apply.ApplyOption{apply.DisableUpdateAnnotation(), apply.Quiet()})
}

func convertConfigMap2Template(cm v1.ConfigMap) (*Template, error) {
	if cm.Labels == nil || cm.Annotations == nil {
		return nil, fmt.Errorf("this configmap is not a valid config-template")
	}
	it := &Template{
		NamespacedName: NamespacedName{
			Name:      strings.Replace(cm.Name, TemplateConfigMapNamePrefix, "", 1),
			Namespace: cm.Namespace,
		},
		Alias:       cm.Annotations[types.AnnotationConfigAlias],
		Description: cm.Annotations[types.AnnotationConfigDescription],
		Sensitive:   cm.Annotations[types.AnnotationConfigSensitive] == SensitiveAnnotationValue,
		Scope:       cm.Labels[types.LabelConfigScope],
		CreateTime:  cm.CreationTimestamp.Time,
		Template:    script.CUE(cm.Data[SaveTemplateKey]),
		MigratedTo:  cm.Annotations[types.AnnotationConfigMigratedTo],
	}
	it.ControllerUID = string(ControllerUID(&cm))
	if cm.Data[SaveSchemaKey] != "" {
		var schema openapi3.Schema
		err := yaml.Unmarshal([]byte(cm.Data[SaveSchemaKey]), &schema)
		if err != nil {
			return nil, fmt.Errorf("fail to parse the schema: %w", err)
		}
		it.Schema = &schema
	}
	if cm.Data[SaveExpandedWriterKey] != "" {
		var config writer.ExpandedWriterConfig
		err := yaml.Unmarshal([]byte(cm.Data[SaveExpandedWriterKey]), &config)
		if err != nil {
			return nil, fmt.Errorf("fail to parse the schema: %w", err)
		}
		it.ExpandedWriter = config
	}
	return it, nil
}

// DeleteTemplate delete the config template
func (k *kubeConfigFactory) DeleteTemplate(ctx context.Context, ns, name string) error {
	var configmap v1.ConfigMap
	if err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: ns, Name: TemplateConfigMapNamePrefix + name}, &configmap); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("the config template %s not found", name)
		}
		return fmt.Errorf("fail to delete the config template %s:%w", name, err)
	}
	return k.cli.Delete(ctx, &configmap)
}

// ListTemplates list the config templates
func (k *kubeConfigFactory) ListTemplates(ctx context.Context, ns, scope string) ([]*Template, error) {
	var templates []*Template
	found := make(map[string]bool)

	var crList configv1alpha1.ConfigTemplateList
	if err := k.cli.List(ctx, &crList, client.InNamespace(ns)); err == nil {
		for i := range crList.Items {
			ct := &crList.Items[i]
			if _, ok := ct.Labels[types.LabelSourceDefinitionName]; ok {
				continue
			}
			found[ct.Namespace+"/"+ct.Name] = true
			it, err := configTemplateCRDToTemplate(ctx, ct)
			if err != nil {
				klog.Warningf("fail to parse the configtemplate %s", ct.Name)
				continue
			}
			if it != nil {
				if scope == "" || it.Scope == scope {
					templates = append(templates, it)
				}
			}
		}
	} else if !apierrors.IsNotFound(err) && !IsCRDTypeMissing(err) {
		return nil, err
	}

	legacy, err := k.ListLegacyTemplates(ctx, ns, scope)
	if err != nil {
		return nil, err
	}
	for _, it := range legacy {
		if !found[it.Namespace+"/"+it.Name] {
			templates = append(templates, it)
		}
	}
	return templates, nil
}

// ListLegacyTemplates lists the legacy config-template-* ConfigMaps only.
func (k *kubeConfigFactory) ListLegacyTemplates(ctx context.Context, ns, scope string) ([]*Template, error) {
	var list = &v1.ConfigMapList{}
	selector, err := labels.Parse(fmt.Sprintf("%s=%s", types.LabelConfigCatalog, types.VelaCoreConfig))
	if err != nil {
		return nil, err
	}
	if err := k.cli.List(ctx, list,
		client.MatchingLabelsSelector{Selector: selector},
		client.InNamespace(ns)); err != nil {
		return nil, err
	}
	var templates []*Template
	for _, item := range list.Items {
		it, err := convertConfigMap2Template(item)
		if err != nil {
			klog.Warningf("fail to parse the configmap %s:%s", item.Name, err.Error())
		}
		if it != nil {
			if scope == "" || it.Scope == scope {
				templates = append(templates, it)
			}
		}
	}
	return templates, nil
}

// applyTemplateLabels merges a caller's labels onto the written object, leaving
// the factory's own labels alone. The factory owns catalog and scope; a caller
// that set either would break the lookups keyed on them.
func applyTemplateLabels(obj metav1.Object, labels map[string]string) {
	if obj == nil || len(labels) == 0 {
		return
	}
	existing := obj.GetLabels()
	if existing == nil {
		existing = map[string]string{}
	}
	for key, value := range labels {
		if _, reserved := existing[key]; reserved {
			continue
		}
		existing[key] = value
	}
	obj.SetLabels(existing)
}

// applyAnnotations merges a caller's annotations onto the written object,
// leaving any the factory already set alone.
func applyAnnotations(obj metav1.Object, annotations map[string]string) {
	if obj == nil || len(annotations) == 0 {
		return
	}
	existing := obj.GetAnnotations()
	if existing == nil {
		existing = map[string]string{}
	}
	for key, value := range annotations {
		existing[key] = value
	}
	obj.SetAnnotations(existing)
}

// LoadTemplate load the template
func (k *kubeConfigFactory) LoadTemplate(ctx context.Context, name, ns string) (*Template, error) {
	var ct configv1alpha1.ConfigTemplate
	switch err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: ns, Name: name}, &ct); {
	case err == nil:
		return configTemplateCRDToTemplate(ctx, &ct)
	case apierrors.IsNotFound(err), IsCRDTypeMissing(err):
		// fall back to the legacy ConfigMap convention
	default:
		return nil, err
	}

	var cm v1.ConfigMap
	if err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: ns, Name: TemplateConfigMapNamePrefix + name}, &cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, ErrTemplateNotFound
		}
		return nil, err
	}
	return convertConfigMap2Template(cm)
}

// configTemplateCRDToTemplate converts a ConfigTemplate CRD to the legacy Template model.
func configTemplateCRDToTemplate(ctx context.Context, ct *configv1alpha1.ConfigTemplate) (*Template, error) {
	cueScript := script.CUE(ct.Spec.Template)
	schema := &openapi3.Schema{}
	if ct.Status.Schema != nil {
		if err := json.Unmarshal(ct.Status.Schema.Raw, schema); err != nil {
			return nil, fmt.Errorf("fail to parse the schema: %w", err)
		}
	} else {
		parsed, err := cueScript.ParsePropertiesToSchemaWithCueX(ctx, "template")
		if err != nil {
			return nil, fmt.Errorf("the properties of the cue script is invalid:%w", err)
		}
		schema = parsed
	}
	value, err := cueScript.ParseToTemplateValueWithCueX(ctx)
	if err != nil {
		return nil, fmt.Errorf("the cue script is invalid:%w", err)
	}
	templateValue := value.LookupPath(cue.ParsePath("template"))
	return &Template{
		NamespacedName: NamespacedName{Name: ct.Name, Namespace: ct.Namespace},
		Alias:          ct.Spec.Alias,
		Description:    ct.Spec.Description,
		Sensitive:      ct.Spec.Sensitive,
		Scope:          string(ct.Spec.Scope),
		CreateTime:     ct.CreationTimestamp.Time,
		Template:       cueScript,
		Schema:         schema,
		ExpandedWriter: writer.ParseExpandedWriterConfig(templateValue),
	}, nil
}

// ParseConfig merge the properties to template and build a config instance
// If the templateName is empty, means creating a secret without the template.
func (k *kubeConfigFactory) ParseConfig(ctx context.Context,
	template NamespacedName, meta Metadata,
) (*Config, error) {
	var secret v1.Secret

	config := &Config{
		Metadata: meta,
		Secret:   &secret,
	}

	if template.Name != "" {
		template, err := k.LoadTemplate(ctx, template.Name, template.Namespace)
		if err != nil {
			return nil, err
		}
		contextValue := icontext.ConfigRenderContext{
			Name:      meta.Name,
			Namespace: meta.Namespace,
		}
		// Compile the config template, once for the Secret, the outputs and the nacos block
		val, err := RenderTemplate(ctx, template.Template, template.ExpandedWriter, contextValue, meta.Properties)
		if err != nil {
			return nil, err
		}
		// Render the validation response and check validation result
		valid := val.LookupPath(cue.ParsePath(TemplateValidationReturns))
		validation := Validation{}
		if valid.Exists() {
			if err := valid.Decode(&validation); err != nil {
				return nil, fmt.Errorf("the validation.$returns format must be validation")
			}
		}
		if len(validation.Message) > 0 {
			return nil, &validation
		}
		// Render the output secret
		output := val.LookupPath(cue.ParsePath(TemplateOutput))
		if output.Exists() {
			if err := output.Decode(&secret); err != nil {
				return nil, fmt.Errorf("the output format must be secret")
			}
		}
		if secret.Type == "" {
			secret.Type = v1.SecretType(fmt.Sprintf("%s/%s", "", template.Name))
		}
		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}
		secret.Labels[types.LabelConfigCatalog] = types.VelaCoreConfig
		secret.Labels[types.LabelConfigType] = template.Name
		secret.Labels[types.LabelConfigType] = template.Name
		secret.Labels[types.LabelConfigScope] = template.Scope

		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		// the Nacos endpoint marker is the config owner's to set, never the template's
		delete(secret.Annotations, types.AnnotationConfigNacosEndpoint)
		secret.Annotations[types.AnnotationConfigSensitive] = fmt.Sprintf("%t", template.Sensitive)
		secret.Annotations[types.AnnotationConfigTemplateNamespace] = template.Namespace
		config.Template = *template

		// Render the expanded writer configuration from the same compile as the Secret
		data, err := writer.RenderForExpandedWriter(template.ExpandedWriter, val)
		if err != nil {
			return nil, fmt.Errorf("fail to render the content for the expanded writer:%w ", err)
		}
		config.ExpandedWriterData = data

		// Render the outputs objects
		outputs := val.LookupPath(cue.ParsePath(TemplateOutputs))
		if outputs.Exists() {
			var objects = map[string]interface{}{}
			if err := outputs.Decode(&objects); err != nil {
				return nil, fmt.Errorf("the outputs is invalid %w", err)
			}
			var objectReferences []v1.ObjectReference
			config.OutputObjects = make(map[string]*unstructured.Unstructured)
			for k := range objects {
				if ob, ok := objects[k].(map[string]interface{}); ok {
					obj := &unstructured.Unstructured{Object: ob}
					config.OutputObjects[k] = obj
					objectReferences = append(objectReferences, v1.ObjectReference{
						Kind:       obj.GetKind(),
						Namespace:  obj.GetNamespace(),
						Name:       obj.GetName(),
						APIVersion: obj.GetAPIVersion(),
					})
				}
			}
			objectReferenceJSON, err := json.Marshal(objectReferences)
			if err != nil {
				return nil, err
			}
			if secret.Data == nil {
				secret.Data = map[string][]byte{}
			}
			secret.Data[SaveObjectReferenceKey] = objectReferenceJSON
		}
	} else {
		secret.Labels = map[string]string{
			types.LabelConfigCatalog: types.VelaCoreConfig,
			types.LabelConfigType:    "",
		}
		secret.Annotations = map[string]string{}
	}
	secret.Namespace = meta.Namespace
	if secret.Name == "" {
		secret.Name = meta.Name
	}
	secret.Annotations[types.AnnotationConfigAlias] = meta.Alias
	secret.Annotations[types.AnnotationConfigDescription] = meta.Description
	pp, err := json.Marshal(meta.Properties)
	if err != nil {
		return nil, err
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	secret.Data[SaveInputPropertiesKey] = pp

	return config, nil
}

// ReadConfig read the config secret
func (k *kubeConfigFactory) ReadConfig(ctx context.Context, namespace, name string) (map[string]interface{}, error) {
	var secret v1.Secret
	if err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: namespace, Name: name}, &secret); err != nil {
		return nil, err
	}
	return ReadConfigSecret(&secret)
}

// ReadConfigSecret returns the input properties a config Secret holds, refusing a
// sensitive one: the Secret-level half of ReadConfig.
func ReadConfigSecret(secret *v1.Secret) (map[string]interface{}, error) {
	if SecretSensitive(secret) {
		return nil, ErrSensitiveConfig
	}
	return SecretInputProperties(secret)
}

// SecretInputProperties returns the input properties a config Secret holds, sensitive or
// not. The sensitive mark guards what users read back; a controller reading a config it
// keeps for its own use, as the application controller reads its source cache entries
// and the Config controller a Nacos endpoint config its owner marked for that use
// (AnnotationConfigNacosEndpoint), reads it whatever the sensitive mark.
func SecretInputProperties(secret *v1.Secret) (map[string]interface{}, error) {
	properties, ok := secret.Data[SaveInputPropertiesKey]
	if !ok || len(properties) == 0 {
		return nil, fmt.Errorf("secret %s/%s has no %s", secret.Namespace, secret.Name, SaveInputPropertiesKey)
	}
	var input = map[string]interface{}{}
	if err := json.Unmarshal(properties, &input); err != nil {
		return nil, fmt.Errorf("%s of secret %s/%s is not json: %w", SaveInputPropertiesKey, secret.Namespace, secret.Name, err)
	}
	return input, nil
}

// RenderTemplate compiles a config template with CueX for the render context and the
// properties, and returns the value the Secret, the outputs and the nacos block are read
// from. The one rule on partial renders lives here, for the CLI and the controller
// alike: an error that says a field does not exist is tolerated for a template without
// a nacos block (the output is then read as absent, as the legacy path always did), and
// never for a template with the block, which is read from this value and would
// otherwise fail with a message about a missing block instead of the real error.
func RenderTemplate(ctx context.Context, template script.CUE, ewc writer.ExpandedWriterConfig, renderCtx icontext.ConfigRenderContext, properties map[string]interface{}) (cue.Value, error) {
	val, err := template.RunAndOutputWithCueX(ctx, renderCtx, properties)
	if err != nil && (!velacue.IsFieldNotExist(err) || ewc.Nacos != nil) {
		return cue.Value{}, err
	}
	return val, nil
}

func (k *kubeConfigFactory) GetConfig(ctx context.Context, namespace, name string, withStatus bool) (*Config, error) {
	var secret v1.Secret
	if err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: namespace, Name: name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, ErrConfigNotFound
		}
		return nil, err
	}
	if secret.Annotations[types.AnnotationConfigSensitive] == SensitiveAnnotationValue {
		return nil, ErrSensitiveConfig
	}
	item, err := convertSecret2Config(&secret)
	if err != nil {
		return nil, err
	}
	if withStatus {
		if err := k.MergeDistributionStatus(ctx, item, item.Namespace); err != nil && !errors.Is(err, ErrNotFoundDistribution) {
			klog.Warningf("fail to merge the status %s:%s", item.Name, err.Error())
		}
	}
	return item, nil
}

// CreateOrUpdateConfig create or update the config.
// Write the expand config to the target server.
// CreateOrUpdateConfigTemplateCR writes the template as a ConfigTemplate CR,
// carrying the caller's labels onto it.
//
// Scope is narrowed the way the CLI narrows it: the legacy model carries free
// strings such as "project", and only "system" has a distinct meaning on the CR.
func (k *kubeConfigFactory) CreateOrUpdateConfigTemplateCR(ctx context.Context, ns string, it *Template) error {
	if it == nil {
		return nil
	}
	ct := &configv1alpha1.ConfigTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: it.Name, Namespace: ns},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, k.cli, ct, func() error {
		applyTemplateLabels(ct, it.Labels)
		stored := ct.Spec.Sensitive
		ct.Spec = configTemplateSpecFromTemplate(it)
		// sensitive is never turned off (the CRD rule refuses it): a template someone
		// marked sensitive stays so when its writer, which knows nothing of the mark,
		// rewrites it
		ct.Spec.Sensitive = ct.Spec.Sensitive || stored
		return nil
	})
	return err
}

// configTemplateSpecFromTemplate maps a template, legacy or parsed, onto the CR
// spec. Legacy scope strings other than "system" (project, env, global written by
// older tools) all become "namespace"; only "system" carries a distinct meaning.
func configTemplateSpecFromTemplate(it *Template) configv1alpha1.ConfigTemplateSpec {
	scope := configv1alpha1.ConfigTemplateScopeNamespace
	if it.Scope == string(configv1alpha1.ConfigTemplateScopeSystem) {
		scope = configv1alpha1.ConfigTemplateScopeSystem
	}
	return configv1alpha1.ConfigTemplateSpec{
		Template:    string(it.Template),
		Scope:       scope,
		Sensitive:   it.Sensitive,
		Alias:       it.Alias,
		Description: it.Description,
	}
}

func (k *kubeConfigFactory) CreateOrUpdateConfig(ctx context.Context, i *Config, _ string) error {
	applyTemplateLabels(i.Secret, i.Labels)
	applyAnnotations(i.Secret, i.Annotations)
	var secret v1.Secret
	if err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: i.Namespace, Name: i.Name}, &secret); err == nil {
		if secret.Labels[types.LabelConfigType] != i.Template.Name {
			return ErrChangeTemplate
		}
		if i.Secret.Type != "" && secret.Type != i.Secret.Type {
			return ErrChangeSecretType
		}
	}

	us, err := toUnstructured(i.Secret, v1.SchemeGroupVersion.WithKind("Secret"))
	if err != nil {
		return err
	}

	if err := k.apiApply(ctx, []*unstructured.Unstructured{us}, []apply.ApplyOption{apply.DisableUpdateAnnotation(), apply.Quiet()}); err != nil {
		return fmt.Errorf("fail to apply the secret: %w", err)
	}
	for key, obj := range i.OutputObjects {
		if err := k.apiApply(ctx, []*unstructured.Unstructured{obj}, []apply.ApplyOption{apply.DisableUpdateAnnotation(), apply.Quiet()}); err != nil {
			return fmt.Errorf("fail to apply the object %s: %w", key, err)
		}
	}
	readConfig := func(ctx context.Context, namespace, name string) (map[string]interface{}, error) {
		return k.ReadConfig(ctx, namespace, name)
	}
	if i.ExpandedWriterData != nil {
		if errs := writer.Write(ctx, i.ExpandedWriterData, readConfig); len(errs) > 0 {
			return errs[0]
		}
	}
	return nil
}

func (k *kubeConfigFactory) ApplyConfigCR(ctx context.Context, cfg *configv1alpha1.Config, properties *v1.Secret) error {
	// The last-applied annotation stays on: the dispatcher's three-way merge then drops a
	// property the caller removed, as the direct write does. A Config, or a properties
	// Secret, the migration library wrote for a legacy config is nobody's in the dispatcher's
	// eyes and is claimed; any other unowned object of the name is left to its refusal.
	opts := []apply.ApplyOption{apply.Quiet(), apply.TakeOverIf(func(existing client.Object) bool { return CreatedByMigration(existing) })}
	if properties != nil {
		us, err := toUnstructured(properties, v1.SchemeGroupVersion.WithKind("Secret"))
		if err != nil {
			return err
		}
		if err := k.apiApply(ctx, []*unstructured.Unstructured{us}, opts); err != nil {
			return fmt.Errorf("fail to apply the properties secret %s: %w", properties.Name, err)
		}
	}
	us, err := toUnstructured(cfg, configv1alpha1.ConfigGroupVersionKind)
	if err != nil {
		return err
	}
	if err := k.apiApply(ctx, []*unstructured.Unstructured{us}, opts); err != nil {
		return fmt.Errorf("fail to apply the config %s: %w", cfg.Name, err)
	}
	return nil
}

// toUnstructured converts a typed object for the dispatcher, with its kind set: the
// converter leaves TypeMeta empty on an object built in code.
func toUnstructured(obj runtime.Object, gvk schema.GroupVersionKind) (*unstructured.Unstructured, error) {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, fmt.Errorf("fail to convert %s to unstructured: %w", strings.ToLower(gvk.Kind), err)
	}
	us := &unstructured.Unstructured{Object: content}
	us.SetGroupVersionKind(gvk)
	return us, nil
}

func (k *kubeConfigFactory) IsExist(ctx context.Context, namespace, name string) (bool, error) {
	var secret v1.Secret
	if err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: namespace, Name: name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// isConfigCRDOwned reports whether secret is a Config CRD's materialized output Secret.
func isConfigCRDOwned(secret *v1.Secret) bool {
	for _, ref := range secret.OwnerReferences {
		if IsConfigOwnerRef(ref) {
			return true
		}
	}
	return false
}

func (k *kubeConfigFactory) ListConfigs(ctx context.Context, namespace, template, scope string, withStatus bool) ([]*Config, error) {
	return k.listConfigSecrets(ctx, namespace, template, scope, false, withStatus)
}

func (k *kubeConfigFactory) ListAllConfigs(ctx context.Context, namespace, template string) ([]*Config, error) {
	return k.listConfigSecrets(ctx, namespace, template, "", true, false)
}

// listConfigSecrets lists the velacore-config Secrets of a namespace as configs. The
// Secrets a Config CR materialises carry the same labels, so only the owner reference
// tells them apart; includeCROwned says whether they are wanted.
func (k *kubeConfigFactory) listConfigSecrets(ctx context.Context, namespace, template, scope string, includeCROwned, withStatus bool) ([]*Config, error) {
	var list = &v1.SecretList{}
	requirement := fmt.Sprintf("%s=%s", types.LabelConfigCatalog, types.VelaCoreConfig)
	if template != "" {
		requirement = fmt.Sprintf("%s,%s=%s", requirement, types.LabelConfigType, template)
	}
	if scope != "" {
		requirement = fmt.Sprintf("%s,%s=%s", requirement, types.LabelConfigScope, scope)
	}
	selector, err := labels.Parse(requirement)
	if err != nil {
		return nil, err
	}
	if err := k.cli.List(ctx, list,
		client.MatchingLabelsSelector{Selector: selector},
		client.InNamespace(namespace)); err != nil {
		return nil, err
	}
	var configs []*Config
	for i := range list.Items {
		item := list.Items[i]
		if !includeCROwned && isConfigCRDOwned(&item) {
			continue
		}
		it, err := convertSecret2Config(&item)
		if err != nil {
			klog.Warningf("fail to parse the secret %s:%s", item.Name, err.Error())
		}
		if it != nil {
			if withStatus {
				if err := k.MergeDistributionStatus(ctx, it, it.Namespace); err != nil && !errors.Is(err, ErrNotFoundDistribution) {
					klog.Warningf("fail to merge the status %s:%s", item.Name, err.Error())
				}
			}
			configs = append(configs, it)
		}
	}
	return configs, nil
}

func (k *kubeConfigFactory) DeleteConfig(ctx context.Context, namespace, name string) error {
	// A Config CR of that name takes the CR path: deleting it recalls everything it owns.
	crBacked, err := ConfigCRExists(ctx, k.cli, namespace, name)
	if err != nil {
		return fmt.Errorf("fail to delete the config %s:%w", name, err)
	}
	if crBacked {
		if err := k.cli.Delete(ctx, &configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("fail to delete the config %s:%w", name, err)
		}
		// the Secret and outputs follow the Config through owner references; the companion
		// properties Secret has none (it must exist before the Config), so it goes here
		if err := DeletePropertiesSecretOf(ctx, k.cli, namespace, name); err != nil {
			return fmt.Errorf("fail to delete the properties secret of config %s:%w", name, err)
		}
		return nil
	}
	var secret v1.Secret
	if err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: namespace, Name: name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("the config %s not found", name)
		}
		return fmt.Errorf("fail to delete the config %s:%w", name, err)
	}
	if secret.Labels[types.LabelConfigCatalog] != types.VelaCoreConfig {
		return fmt.Errorf("found a secret but is not a config")
	}

	if objects, exist := secret.Data[SaveObjectReferenceKey]; exist {
		var objectReferences []v1.ObjectReference
		if err := json.Unmarshal(objects, &objectReferences); err != nil {
			return err
		}
		for _, obj := range objectReferences {
			if err := k.cli.Delete(ctx, convertObjectReference2Unstructured(obj)); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("fail to clear the object %s:%w", obj.Name, err)
			}
		}
	}

	return k.cli.Delete(ctx, &secret)
}

func (k *kubeConfigFactory) MergeDistributionStatus(ctx context.Context, config *Config, namespace string) error {
	app := &v1beta1.Application{}
	if err := k.cli.Get(ctx, pkgtypes.NamespacedName{Namespace: namespace, Name: DefaultDistributionName(config.Name)}, app); err != nil {
		if apierrors.IsNotFound(err) {
			return ErrNotFoundDistribution
		}
		return err
	}
	var targets []*ClusterTargetStatus
	for _, policy := range app.Spec.Policies {
		if policy.Type == v1alpha1.TopologyPolicyType {
			status := workflowv1alpha1.WorkflowStepPhasePending
			message := ""
			if app.Status.Workflow != nil {
				for _, step := range app.Status.Workflow.Steps {
					if policy.Name == strings.Replace(step.Name, "deploy-", "", 1) {
						status = step.Phase
						message = step.Message
					}
				}
			}
			var spec v1alpha1.TopologyPolicySpec
			if err := json.Unmarshal(policy.Properties.Raw, &spec); err == nil {
				for _, clu := range spec.Clusters {
					targets = append(targets, &ClusterTargetStatus{
						ClusterTarget: ClusterTarget{
							Namespace:   spec.Namespace,
							ClusterName: clu,
						},
						Application: NamespacedName{Name: app.Name, Namespace: app.Namespace},
						Status:      string(status),
						Message:     message,
					})
				}
			}
		}
	}
	config.Targets = append(config.Targets, targets...)
	return nil
}

func (k *kubeConfigFactory) CreateOrUpdateDistribution(ctx context.Context, ns, name string, ads *CreateDistributionSpec) error {
	policies := convertTarget2TopologyPolicy(ads.Targets)
	if len(policies) == 0 {
		return ErrNoConfigOrTarget
	}
	// create the share policy
	shareSpec := v1alpha1.SharedResourcePolicySpec{
		Rules: []v1alpha1.SharedResourcePolicyRule{{
			Selector: v1alpha1.ResourcePolicyRuleSelector{
				CompNames: []string{name},
			},
		}},
	}
	properties, err := json.Marshal(shareSpec)
	if err == nil {
		policies = append(policies, v1beta1.AppPolicy{
			Type: v1alpha1.SharedResourcePolicyType,
			Name: "share-config",
			Properties: &runtime.RawExtension{
				Raw: properties,
			},
		})
	}
	// Apply-once with no rules makes the ResourceTracker record the copies' metadata only:
	// it is cluster scoped, and a full record would hold the Secret's data.
	applyOnce, err := json.Marshal(v1alpha1.ApplyOncePolicySpec{Enable: true})
	if err != nil {
		return err
	}
	policies = append(policies, v1beta1.AppPolicy{
		Type:       v1alpha1.ApplyOncePolicyType,
		Name:       "apply-once",
		Properties: &runtime.RawExtension{Raw: applyOnce},
	})

	// Released, never deleted: removing a copy from a target is left to whoever manages it,
	// so dropping a target or deleting the distribution leaves the copy in place without its
	// owner labels. The copies stay in each version's own tracker: one recorded where the
	// next version finds it (strategy never puts it in the root tracker) reads as deployed,
	// and its deploy step would never write the Config's current value.
	orphan := v1alpha1.GarbageCollectPropagation(v1alpha1.GarbageCollectPropagationOrphan)
	keep, err := json.Marshal(v1alpha1.GarbageCollectPolicySpec{
		Rules: []v1alpha1.GarbageCollectPolicyRule{{
			Selector:    v1alpha1.ResourcePolicyRuleSelector{CompNames: []string{name}},
			Strategy:    v1alpha1.GarbageCollectStrategyOnAppUpdate,
			Propagation: &orphan,
		}},
	})
	if err != nil {
		return err
	}
	policies = append(policies, v1beta1.AppPolicy{
		Type:       v1alpha1.GarbageCollectPolicyType,
		Name:       "keep-copies",
		Properties: &runtime.RawExtension{Raw: keep},
	})

	var objects []map[string]string
	for _, s := range ads.Configs {
		objects = append(objects, map[string]string{
			"name":      s.Name,
			"namespace": s.Namespace,
			"resource":  "secret",
		})
	}
	if len(objects) == 0 {
		return ErrNoConfigOrTarget
	}

	objectsBytes, err := json.Marshal(map[string][]map[string]string{"objects": objects})
	if err != nil {
		return err
	}

	reqByte, err := json.Marshal(ads)
	if err != nil {
		return err
	}
	annotations := map[string]string{
		types.AnnotationConfigDistributionSpec: string(reqByte),
		oam.AnnotationPublishVersion:           util.GenerateVersion("config"),
		types.AnnotationConfigDistributedBy:    ns + "/" + name,
	}
	// Written even when empty: the apply merges annotations, so leaving it out would keep
	// whatever record the Config controller wrote for an earlier distribution.
	versionsByte, err := json.Marshal(distributionVersions(ctx, k.cli, ns, ads))
	if err != nil {
		return err
	}
	annotations[types.AnnotationConfigDistributedVersions] = string(versionsByte)

	distribution := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels: map[string]string{
				types.LabelSourceOfTruth: types.FromInner,
				// This label will override the secret label, then change the catalog of the distributed secrets.
				types.LabelConfigCatalog: types.CatalogConfigDistribution,
			},
			Annotations: annotations,
		},
		Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{
				{
					Name:       name,
					Type:       v1alpha1.RefObjectsComponentType,
					Properties: &runtime.RawExtension{Raw: objectsBytes},
				},
			},
			Policies: policies,
		},
	}
	us, err := toUnstructured(distribution, v1beta1.SchemeGroupVersion.WithKind(v1beta1.ApplicationKind))
	if err != nil {
		return err
	}

	return k.apiApply(ctx, []*unstructured.Unstructured{us}, []apply.ApplyOption{apply.DisableUpdateAnnotation(), apply.Quiet()})
}

func (k *kubeConfigFactory) ListDistributions(ctx context.Context, ns string) ([]*Distribution, error) {
	var apps v1beta1.ApplicationList
	if err := k.cli.List(ctx, &apps, client.MatchingLabels{
		types.LabelSourceOfTruth: types.FromInner,
		types.LabelConfigCatalog: types.CatalogConfigDistribution,
	}, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	var list []*Distribution
	for _, app := range apps.Items {
		dis := &Distribution{
			Name:        app.Name,
			Namespace:   app.Namespace,
			CreatedTime: app.CreationTimestamp.Time,
			Application: pkgtypes.NamespacedName{
				Namespace: app.Namespace,
				Name:      app.Name,
			},
			Status: app.Status,
		}
		if spec, ok := app.Annotations[types.AnnotationConfigDistributionSpec]; ok {
			var req CreateDistributionSpec
			if err := json.Unmarshal([]byte(spec), &req); err == nil {
				dis.Targets = req.Targets
				dis.Configs = req.Configs
			}
		}
		list = append(list, dis)
	}
	return list, nil
}

// DeleteDistribution recalls a distribution: it deletes the copies it made in its targets (see
// recallCopy), then the Application. If any target fails, the Application stays, so a retry can
// finish. Deleting the Application any other way releases the copies instead, since removing one
// is a manual action and this is it.
func (k *kubeConfigFactory) DeleteDistribution(ctx context.Context, ns, name string) error {
	app := &v1beta1.Application{}
	if err := k.cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, app); err != nil {
		if apierrors.IsNotFound(err) {
			return ErrNotFoundDistribution
		}
		return err
	}
	if app.Labels[types.LabelConfigCatalog] == types.CatalogConfigDistribution {
		var spec CreateDistributionSpec
		if err := json.Unmarshal([]byte(app.Annotations[types.AnnotationConfigDistributionSpec]), &spec); err != nil {
			return fmt.Errorf("cannot read the targets of distribution %s/%s to recall its copies: %w", ns, name, err)
		}
		var errs []error
		for _, target := range spec.Targets {
			for _, cfg := range spec.Configs {
				if target == nil || cfg == nil {
					continue
				}
				if err := recallCopy(ctx, k.cli, app, target, cfg.Name); err != nil {
					errs = append(errs, err)
				}
			}
		}
		if err := errors.Join(errs...); err != nil {
			return fmt.Errorf("kept distribution %s/%s: %w", ns, name, err)
		}
	}
	if err := k.cli.Delete(ctx, app); err != nil {
		if apierrors.IsNotFound(err) {
			return ErrNotFoundDistribution
		}
		return err
	}
	return nil
}

func convertTarget2TopologyPolicy(targets []*ClusterTarget) (policies []v1beta1.AppPolicy) {
	for _, target := range targets {
		policySpec := v1alpha1.TopologyPolicySpec{
			Placement: v1alpha1.Placement{
				Clusters: []string{target.ClusterName},
			},
			Namespace: target.Namespace,
		}
		properties, err := json.Marshal(policySpec)
		if err == nil {
			policies = append(policies, v1beta1.AppPolicy{
				Type: v1alpha1.TopologyPolicyType,
				Name: fmt.Sprintf("%s-%s", target.ClusterName, target.Namespace),
				Properties: &runtime.RawExtension{
					Raw: properties,
				},
			})
		}
	}
	return
}

func convertSecret2Config(se *v1.Secret) (*Config, error) {
	if se == nil || se.Labels == nil {
		return nil, fmt.Errorf("this secret is not a valid config secret")
	}
	config := &Config{
		Metadata: Metadata{
			NamespacedName: NamespacedName{
				Name:      se.Name,
				Namespace: se.Namespace,
			},
		},
		CreateTime: se.CreationTimestamp.Time,
		Secret:     se,
		Template: Template{
			NamespacedName: NamespacedName{
				Name: se.Labels[types.LabelConfigType],
			},
		},
	}
	if se.Annotations != nil {
		config.Alias = se.Annotations[types.AnnotationConfigAlias]
		config.Description = se.Annotations[types.AnnotationConfigDescription]
		config.Template.Namespace = se.Annotations[types.AnnotationConfigTemplateNamespace]
		config.Template.Sensitive = se.Annotations[types.AnnotationConfigSensitive] == SensitiveAnnotationValue
	}
	if !config.Template.Sensitive && len(se.Data[SaveInputPropertiesKey]) > 0 {
		var properties = map[string]interface{}{}
		if err := yaml.Unmarshal(se.Data[SaveInputPropertiesKey], &properties); err != nil {
			return nil, err
		}
		config.Properties = properties
	}
	if !config.Template.Sensitive {
		config.Secret = se
	} else {
		seCope := se.DeepCopy()
		seCope.Data = nil
		seCope.StringData = nil
		config.Secret = seCope
	}
	if content, ok := se.Data[SaveObjectReferenceKey]; ok {
		var objectReferences []v1.ObjectReference
		if err := json.Unmarshal(content, &objectReferences); err != nil {
			klog.Warningf("the object references are invalid, config:%s", se.Name)
		}
		config.ObjectReferences = objectReferences
	}
	return config, nil
}

func convertObjectReference2Unstructured(ref v1.ObjectReference) *unstructured.Unstructured {
	var obj unstructured.Unstructured
	obj.SetAPIVersion(ref.APIVersion)
	obj.SetNamespace(ref.Namespace)
	obj.SetKind(ref.Kind)
	obj.SetName(ref.Name)
	return &obj
}

// DefaultDistributionName generate the distribution name by a config name
func DefaultDistributionName(configName string) string {
	return fmt.Sprintf("distribute-%s", configName)
}
