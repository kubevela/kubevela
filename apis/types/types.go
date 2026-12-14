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

package types

import "github.com/oam-dev/kubevela/pkg/oam"

const (
	// KubeVelaName name of kubevela
	KubeVelaName = "kubevela"
	// VelaCoreName name of vela-core
	VelaCoreName = "vela-core"
)

const (
	// DefaultKubeVelaReleaseName defines the default name of KubeVela Release
	DefaultKubeVelaReleaseName = "kubevela"
	// DefaultKubeVelaChartName defines the default chart name of KubeVela, this variable MUST align to the chart name of this repo
	DefaultKubeVelaChartName = "vela-core"
	// DefaultKubeVelaVersion defines the default version needed for KubeVela chart
	DefaultKubeVelaVersion = ">0.0.0-0"
	// DefaultEnvName defines the default environment name for Apps created by KubeVela
	DefaultEnvName = "default"
	// DefaultAppNamespace defines the default K8s namespace for Apps created by KubeVela
	DefaultAppNamespace = "default"
	// AutoDetectWorkloadDefinition defines the default workload type for ComponentDefinition which doesn't specify a workload
	AutoDetectWorkloadDefinition = "autodetects.core.oam.dev"
	// KubeVelaControllerDeployment defines the KubeVela controller's deployment name
	KubeVelaControllerDeployment = "kubevela-vela-core"
)

// DefaultKubeVelaNS defines the default KubeVela namespace in Kubernetes
var DefaultKubeVelaNS = "vela-system"

const (
	// AnnoDefinitionDescription is the annotation which describe what is the capability used for in a WorkloadDefinition/TraitDefinition Object
	AnnoDefinitionDescription = "definition.oam.dev/description"
	// AnnoDefinitionExampleURL is the annotation which describe url of usage examples of the capability, it will be loaded in documentation generate.
	AnnoDefinitionExampleURL = "definition.oam.dev/example-url"
	// AnnoDefinitionAlias is the annotation for definition alias
	AnnoDefinitionAlias = "definition.oam.dev/alias"
	// AnnoDefinitionIcon is the annotation which describe the icon url
	AnnoDefinitionIcon = "definition.oam.dev/icon"
	// AnnoDefinitionAppliedWorkloads is the annotation which describe what is the workloads used for in a TraitDefinition Object
	AnnoDefinitionAppliedWorkloads = "definition.oam.dev/appliedWorkloads"
	// AnnoDefinitionRedispatchOnWorkflowRun, set to "true" on a ComponentDefinition,
	// makes every workflow run apply its components again, as
	// app.oam.dev/autoUpdate does for a whole Application. It is for definitions
	// whose output can change while the component's properties stay the same,
	// such as addon and crate, which fetch from a registry when they render.
	AnnoDefinitionRedispatchOnWorkflowRun = "definition.oam.dev/redispatch-on-workflow-run"
	// LabelDefinition is the label for definition
	LabelDefinition = "definition.oam.dev"
	// LabelDefinitionName is the label for definition name
	LabelDefinitionName = "definition.oam.dev/name"
	// LabelDefinitionCrate is the crate a definition came from.
	LabelDefinitionCrate = "definition.oam.dev/crate"
	// LabelDefinitionCrateAPIVersion is the crate API line a definition belongs to.
	LabelDefinitionCrateAPIVersion = "definition.oam.dev/crate-api-version"
	// AnnoDefinitionCrateFullName carries the untruncated {crate}-{apiVersion}-{name}
	// identity, for definitions whose full name exceeds the 253-char object-name
	// limit and therefore had to be truncated and hashed.
	AnnoDefinitionCrateFullName = "definition.oam.dev/crate-full-name"
	// LabelDefinitionReplacesPrefix starts the label, set to "true", a
	// definition carries for each older definition name it replaces. The rest
	// of the key is the name, or a digest of it when the name is not a valid
	// label name (a crate reference, or longer than 63 characters).
	LabelDefinitionReplacesPrefix = "replaces.definition.oam.dev/"
	// AnnoDefinitionReplaces holds the older definition names a definition
	// replaces, exactly as Applications write them, sorted and comma-separated.
	AnnoDefinitionReplaces = "definition.oam.dev/replaces"
	// AnnoCrateVersion records, on the crate's owned Application, the crate
	// package version (the published tag) that was fetched and installed.
	AnnoCrateVersion = "crates.oam.dev/version"
	// AnnoCrateLines records, on the crate's owned Application, every line and
	// whether it installed, as a JSON object such as {"v1":false,"v2":true}.
	AnnoCrateLines = "crates.oam.dev/lines"
	// AnnoCrateLineSources records, on the crate's owned Application, the
	// definition module each installed line names as its source and the
	// registry revision it was read at, as a JSON object such as
	// {"v2":{"name":"kit-defs","version":"2.3.0","revision":"2.3.0@sha256:..."}}.
	// It is absent when no installed line names a module.
	AnnoCrateLineSources = "crates.oam.dev/line-sources"
	// AnnoCrateOrigin records, on the crate's owned Application, where the
	// crate itself was read: its registry, exact version, the range that
	// version was resolved from, and the registry revision, as a JSON object
	// such as {"name":"s3","version":"1.2.3","registry":"catalog","range":"~1.2.0","revision":"1.2.3@sha256:..."}.
	// Its version is AnnoCrateVersion's; a crate read from files has no origin.
	AnnoCrateOrigin = "crates.oam.dev/origin"
	// AnnoDefinitionCrateVersion is the 1.12.0-alpha.3 spelling of
	// AnnoCrateVersion, still read on Applications that release wrote.
	// Deprecated: removed in v1.13.
	AnnoDefinitionCrateVersion = "definition.oam.dev/crate-version"
	// LabelDefinitionDeprecated is the older spelling of the deprecated mark; read a
	// definition's marks with oam.LifecycleOf, which takes both.
	LabelDefinitionDeprecated = "custom.definition.oam.dev/deprecated"
	// LabelDefinitionHidden is the label which describe whether the capability is hidden by UI
	LabelDefinitionHidden = "custom.definition.oam.dev/ui-hidden"
	// LabelNodeRoleGateway gateway role of node
	LabelNodeRoleGateway = "node-role.kubernetes.io/gateway"
	// LabelNodeRoleWorker worker role of node
	LabelNodeRoleWorker = "node-role.kubernetes.io/worker"
	// AnnoIngressControllerHTTPSPort define ingress controller listen port for https
	AnnoIngressControllerHTTPSPort = "ingress.controller/https-port"
	// AnnoIngressControllerHTTPPort define ingress controller listen port for http
	AnnoIngressControllerHTTPPort = "ingress.controller/http-port"
	// AnnoIngressControllerHost define ingress controller externally host
	AnnoIngressControllerHost = "ingress.controller/host"
	// LabelConfigType is the label marked as the template that generated the config.
	LabelConfigType = "config.oam.dev/type"
	// LabelConfigCatalog is the label marked as the secret generated from the config.
	LabelConfigCatalog = "config.oam.dev/catalog"
	// LabelConfigSubType is the sub-type for a config type
	LabelConfigSubType = "config.oam.dev/sub-type"
	// LabelConfigProject is the label for config project
	LabelConfigProject = "config.oam.dev/project"
	// LabelConfigSyncToMultiCluster is the label to decide whether a config will be synchronized to multi-cluster
	LabelConfigSyncToMultiCluster = "config.oam.dev/multi-cluster"
	// LabelConfigIdentifier is the label for config identifier
	LabelConfigIdentifier = "config.oam.dev/identifier"
	// LabelConfigScope is the label for config scope
	LabelConfigScope = "config.oam.dev/scope"
	// AnnotationConfigSensitive is the annotation for the sensitization
	AnnotationConfigSensitive = "config.oam.dev/sensitive"
	// AnnotationConfigTemplateNamespace is the annotation for the template namespace
	AnnotationConfigTemplateNamespace = "config.oam.dev/template-namespace"
	// AnnotationConfigDescription is the annotation for config description
	AnnotationConfigDescription = "config.oam.dev/description"
	// AnnotationConfigAlias is the annotation for config alias
	AnnotationConfigAlias = "config.oam.dev/alias"
	// LabelConfigCreatedBy records which tool created a Config or ConfigTemplate CR.
	// Migration sets it so a later run can tell its own CRs from hand-made ones.
	LabelConfigCreatedBy = "config.oam.dev/created-by"
	// ConfigCreatedByMigration is the LabelConfigCreatedBy value for CRs written by
	// legacy-to-CRD migration.
	ConfigCreatedByMigration = "migration"
	// AnnotationConfigMigratedTo is set on a legacy template ConfigMap or config Secret
	// once migration has adopted it, holding the UID of the CR that now owns it.
	AnnotationConfigMigratedTo = "config.oam.dev/migrated-to"
	// AnnotationConfigAdoptBy is set on a legacy config Secret by migration right before it
	// creates the Config of that name; the Config controller adopts the Secret, and the
	// outputs it records, for that Config on sight, and both remove the mark. Writing it
	// takes write access to the Secret, which is what makes it a proof.
	AnnotationConfigAdoptBy = "config.oam.dev/adopt-by"
	// AnnotationConfigOutputOf names the Config, as <namespace>/<name>, that a cluster-scoped
	// output belongs to. A namespaced owner reference on a cluster-scoped object is one the
	// garbage collector cannot resolve, so the mark stands in for it.
	AnnotationConfigOutputOf = "config.oam.dev/output-of"
	// AnnotationConfigNacosEndpoint set to "true" lets a sensitive config serve as the
	// Nacos endpoint a ConfigTemplate's nacos block names; without it the Config
	// controller refuses a sensitive endpoint config. Its owner sets it: on a Config CR,
	// which the controller carries to the Config's Secret, or on a legacy config Secret.
	AnnotationConfigNacosEndpoint = "config.oam.dev/nacos-endpoint"
	// AnnotationConfigPropertiesOf marks the companion Secret that holds a sensitive
	// Config's properties (spec.propertiesFrom), with the Config's name as value (an
	// annotation: a Config name may be longer than a label value allows). The CLI, the
	// workflow step and migration write such a Secret only where one of theirs stands,
	// and the Config's deletion takes it.
	AnnotationConfigPropertiesOf = "config.oam.dev/properties-of"
	// AnnotationConfigMigrate set to "false" on a legacy object tells migration to
	// leave it alone.
	AnnotationConfigMigrate = "config.oam.dev/migrate"
	// AnnotationConfigDistributionSpec is the annotation key of the application that distributes the configs
	AnnotationConfigDistributionSpec = "config.oam.dev/distribution-spec"
	// AnnotationConfigDistributedVersions records, on a distribution Application, the version of each
	// Config it last copied (pkg/config.DistributionVersion), keyed <namespace>/<name>. The Config
	// controller publishes the distribution again when a Config's version moves past it.
	AnnotationConfigDistributedVersions = "config.oam.dev/distributed-versions"
	// AnnotationConfigLastSyncAt is the annotation recording when a source cache entry was last refreshed (RFC3339).
	AnnotationConfigLastSyncAt = "config.oam.dev/last-sync-at"
	// AnnotationConfigLastAccessed is the annotation recording when a stale source cache entry was last served (RFC3339).
	// It is stamped only on the stale-serve path, so it advances only while an entry is still in use but no longer being refreshed.
	AnnotationConfigLastAccessed = "config.oam.dev/last-accessed"
	// AnnotationConfigTTL is the annotation recording the effective cache TTL (a Go duration string) for a source cache entry.
	// It is stamped at write time so a context-free sweeper can compute the collection deadline without re-evaluating the source CUE.
	AnnotationConfigTTL = "config.oam.dev/ttl"
	// AnnotationConfigTemplate is the annotation recording the ConfigTemplate name a source cache entry was rendered against.
	AnnotationConfigTemplate = "config.oam.dev/template"
	// LabelSourceDefinitionName is the label recording the name of the SourceDefinition that owns a ConfigTemplate or cache entry.
	LabelSourceDefinitionName = "sourcedefinition.oam.dev/name"
	// LabelSourceDefinitionNamespace is the label recording the namespace of the owning SourceDefinition.
	LabelSourceDefinitionNamespace = "sourcedefinition.oam.dev/namespace"

	// LabelSourceContextPrefix prefixes one label per context value that both
	// contributed to a cache entry's identity and is expressible as a label
	// value, e.g. "sourcedefinition.oam.dev/ctx.cluster: prod-cluster". These
	// exist to be selected on; the full context is in AnnotationSourceContext.
	LabelSourceContextPrefix = "sourcedefinition.oam.dev/ctx."

	// AnnotationSourceKeyInputs records which context values formed the entry's
	// identity, as a JSON array - the answer to "why is this entry distinct?".
	AnnotationSourceKeyInputs = "sourcedefinition.oam.dev/key-inputs"
	// AnnotationSourceContext records those values as a JSON object, including
	// the ones no label could hold: a struct, or a label value containing
	// characters legal there and illegal in a label value.
	AnnotationSourceContext = "sourcedefinition.oam.dev/context"
	// AnnotationSourceProperties records the binding's properties as JSON. They
	// are already plaintext in the Application spec, so recording them here
	// exposes nothing new - unlike the resolved output, which stays in the
	// Secret's data where encryption-at-rest covers it.
	AnnotationSourceProperties = "sourcedefinition.oam.dev/properties"
	// AnnotationSourcePropertiesTruncated marks properties too large to record
	// whole, so a reader does not mistake a clipped value for the real one.
	AnnotationSourcePropertiesTruncated = "sourcedefinition.oam.dev/properties-truncated"
	// AnnotationSourceTemplateHash fingerprints the definition that produced the
	// entry, so entries orphaned by an edit can be told from live ones.
	AnnotationSourceTemplateHash = "sourcedefinition.oam.dev/template-hash"
)

const (
	// StatusDeployed represents the App was deployed
	StatusDeployed = "Deployed"
	// StatusStaging represents the App was changed locally and it's spec is diff from the deployed one, or not deployed at all
	StatusStaging = "Staging"
)

// Config contains key/value pairs
type Config map[string]string

// EnvMeta stores the namespace for app environment
type EnvMeta struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Labels    string `json:"labels"`
	Current   string `json:"current"`
}

const (
	// TagCommandType used for tag cli category
	TagCommandType = "commandType"

	// TagCommandOrder defines the order
	TagCommandOrder = "commandOrder"

	// TypeStart defines one category
	TypeStart = "Getting Started"

	// TypeApp defines one category
	TypeApp = "Managing Applications"

	// TypeCD defines workflow Management operations
	TypeCD = "Continuous Delivery"

	// TypeExtension defines one category
	TypeExtension = "Managing Extensions"

	// TypeSystem defines one category
	TypeSystem = "System Tools"

	// TypeAuxiliary defines auxiliary commands
	TypeAuxiliary = "Auxiliary Tools"

	// TypePlatform defines platform management commands
	TypePlatform = "Managing Platform"

	// TypeLegacy defines legacy commands
	TypeLegacy = "Legacy Commands"

	// TypeDefManagement defines definition management commands
	TypeDefManagement = "Definition Management"

	// TypeDefGeneration defines definition generation commands
	TypeDefGeneration = "Code Generation"

	// TypeDefModule defines Go definition module commands
	TypeDefModule = "Go Definition Modules"
)

// LabelArg is the argument `label` of a definition
const LabelArg = "label"

// DefaultFilterAnnots are annotations that won't pass to workload or trait
var DefaultFilterAnnots = []string{
	oam.AnnotationInplaceUpgrade,
	oam.AnnotationFilterLabelKeys,
	oam.AnnotationFilterAnnotationKeys,
	oam.AnnotationLastAppliedConfiguration,
}

// ConfigType is the type of config
type ConfigType string

const (
	// TerraformProvider is the config type for terraform provider
	TerraformProvider = "terraform-provider"
	// DexConnector is the config type for dex connector
	DexConnector = "dex-connector"
	// ImageRegistry is the config type for image registry
	ImageRegistry = "image-registry"
	// HelmRepository is the config type for Helm chart repository
	HelmRepository = "helm-repository"
	// CatalogConfigDistribution is the catalog type
	CatalogConfigDistribution = "config-distribution"
)

const (
	// TerraformComponentPrefix is the prefix of component type of terraform-xxx
	TerraformComponentPrefix = "terraform-"

	// ProviderAppPrefix is the prefix of the application to create a Terraform Provider
	ProviderAppPrefix = "config-terraform-provider"
	// ProviderNamespace is the namespace of Terraform Cloud Provider
	ProviderNamespace = "default"
	// VelaCoreConfig is to mark application, config and its secret or Terraform provider lelong to a KubeVela config
	VelaCoreConfig = "velacore-config"
)

const (
	// LabelSourceOfTruth describes the source of this app
	LabelSourceOfTruth = "app.oam.dev/source-of-truth"

	// FromCR means the data source of truth is from k8s CR
	FromCR = "from-k8s-resource"
	// FromUX means the data source of truth is from velaux data store
	FromUX = "from-velaux"
	// FromInner means the data source of truth is from KubeVela inner usage
	// the configuration that don't want to be synced
	// the addon application should be synced, but set to readonly mode
	FromInner = "from-inner-system"
)
