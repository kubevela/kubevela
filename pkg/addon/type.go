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

package addon

import (
	"github.com/getkin/kin-openapi/openapi3"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/utils/schema"
)

// UIData contains all information represent an addon for UI
type UIData struct {
	Meta

	APISchema *openapi3.Schema      `json:"schema"`
	UISchema  []*schema.UIParameter `json:"uiSchema"`
	// DefaultUISchema is the form generated from the addon's parameter, or
	// nil where it could not be generated.
	DefaultUISchema []*schema.UIParameter `json:"defaultUISchema,omitempty"`

	// Detail is README.md in an addon
	Detail string `json:"detail,omitempty"`

	Definitions      []ElementFile `json:"definitions"`
	CUEDefinitions   []ElementFile `json:"CUEDefinitions"`
	ConfigTemplates  []ElementFile `json:"configTemplates"`
	Parameters       string        `json:"parameters"`
	GlobalParameters string        `json:"globalParameters"`
	RegistryName     string        `json:"registryName"`

	AvailableVersions []string `json:"availableVersions"`
}

// InstallPackage contains all necessary files that can be installed for an addon
type InstallPackage struct {
	Meta

	// Definitions and CUEDefinitions are converted as OAM X-Definitions, they will only in control plane cluster
	Definitions    []ElementFile `json:"definitions"`
	CUEDefinitions []ElementFile `json:"CUEDefinitions"`

	// GoDefModule contains Go-based definition module info when godef/ folder exists
	GoDefModule *GoDefModule `json:"goDefModule,omitempty"`

	ConfigTemplates []ElementFile `json:"configTemplates"`

	// YAMLViews and CUEViews are the instances of velaql, they will only in control plane cluster
	YAMLViews []ElementFile `json:"YAMLViews"`
	CUEViews  []ElementFile `json:"CUEViews"`
	// DefSchemas are UI schemas read by VelaUX, it will only be installed in control plane clusters
	DefSchemas []ElementFile `json:"defSchemas,omitempty"`

	Parameters string `json:"parameters"`

	// CUETemplates and YAMLTemplates are resources needed to be installed in managed clusters
	CUETemplates   []ElementFile        `json:"CUETemplates"`
	YAMLTemplates  []ElementFile        `json:"YAMLTemplates,omitempty"`
	AppTemplate    *v1beta1.Application `json:"appTemplate"`
	AppCueTemplate ElementFile          `json:"appCueTemplate,omitempty"`
	Notes          ElementFile          `json:"notes,omitempty"`

	// Imports are the addon's crates/_imports.cue entries: external crates
	// the addon references, each installed as a type: crate component in
	// the rendered addon Application. Empty when the addon has no
	// crates/_imports.cue file.
	Imports []CrateImport `json:"imports,omitempty"`

	// InlineCrates are crates developed directly inside the addon's own
	// crates/<name>/ directories and parsed from the addon's own
	// bundled files -- no registry, no fetch.
	// Empty when the addon has no inline crates.
	InlineCrates []*crate.Crate `json:"inlineCrates,omitempty"`

	// Plan is what this enable installs, set once the arguments are planned.
	Plan *Plan `json:"-"`

	// KeptCrates are the crates the installed addon Application installs
	// that this version does not, kept while Applications use them; set by
	// KeepCrateLinesInUse.
	KeptCrates []KeptCrate `json:"-"`

	// PreviousVersion is the version the addon's most recent version change
	// came from, read from the installed addon Application; empty on a fresh
	// install.
	PreviousVersion string `json:"-"`

	// Namespace is the namespace the addon installs into; empty is
	// types.DefaultKubeVelaNS.
	Namespace string `json:"-"`

	// Hub is the hub the addon renders against; nil when it is not read or
	// could not be.
	Hub *HubContext `json:"-"`

	// PreviousParameters and PreviousScenarios are the parameters and
	// scenarios the addon's most recent parameter change came from; nil on a
	// fresh install.
	PreviousParameters map[string]any  `json:"-"`
	PreviousScenarios  map[string]bool `json:"-"`
}

// HubContext is the hub as an addon's templates see it: the cluster's and
// vela-core's versions as context.cluster.kubernetesVersion and velaVersion,
// and vela-core's feature gates as context.system.featureGates. Each is
// empty when unknown.
type HubContext struct {
	KubernetesVersion string          `json:"kubernetesVersion,omitempty"`
	VelaVersion       string          `json:"velaVersion,omitempty"`
	FeatureGates      map[string]bool `json:"featureGates,omitempty"`
}

// WholeAddonPackage contains all infos of an addon
type WholeAddonPackage struct {
	InstallPackage

	APISchema *openapi3.Schema `json:"schema"`
	// DefaultUISchema is the form generated from the addon's parameter, or
	// nil where it could not be generated.
	DefaultUISchema []*schema.UIParameter `json:"defaultUISchema,omitempty"`

	// Detail is README.md in an addon
	Detail            string   `json:"detail,omitempty"`
	AvailableVersions []string `json:"availableVersions"`
	RegistryName      string   `json:"registryName"`
}

// Meta defines the format for a single addon
type Meta struct {
	Name        string   `json:"name" validate:"required"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Icon        string   `json:"icon"`
	URL         string   `json:"url,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	// UXPlugins used for velaux plugins download/install with the use of addon registry.
	UXPlugins          map[string]string   `json:"uxPlugins,omitempty"`
	DeployTo           *DeployTo           `json:"deployTo,omitempty"`
	Dependencies       []*Dependency       `json:"dependencies,omitempty"`
	NeedNamespace      []string            `json:"needNamespace,omitempty"`
	Invisible          bool                `json:"invisible"`
	SystemRequirements *SystemRequirements `json:"system,omitempty"`
	// Annotations used for addon maintainers to add their own description or extensions to metadata.
	Annotations map[string]string `json:"annotations,omitempty"`
	// Conditions are read from metadata.cue, never from metadata.yaml.
	Conditions *Conditions `json:"conditions,omitempty"`
}

// DeployTo defines where the addon to deploy to
type DeployTo struct {
	// This field keep the compatible for older case
	LegacyRuntimeCluster bool `json:"runtime_cluster,omitempty"`
	DisableControlPlane  bool `json:"disableControlPlane"`
	RuntimeCluster       bool `json:"runtimeCluster"`
}

// Dependency defines the other addons it depends on
type Dependency struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

// ElementFile can be addon's definition or addon's component
type ElementFile struct {
	Data string
	Name string
}

// SystemRequirements is this addon need version
type SystemRequirements struct {
	VelaVersion       string `json:"vela,omitempty"`
	KubernetesVersion string `json:"kubernetes,omitempty"`
	// FeatureGates are the vela-core feature gates the addon needs on.
	FeatureGates []string `json:"featureGates,omitempty"`
}

// GoDefModule contains information about a Go-based definition module in an addon
type GoDefModule struct {
	// Path is the path to the godef/ directory
	Path string `json:"path"`
	// ModuleYAML is the contents of the module.yaml file
	ModuleYAML string `json:"moduleYAML,omitempty"`
	// GoFiles contains the Go source files
	GoFiles []ElementFile `json:"goFiles,omitempty"`
	// GoMod is the go.mod file content
	GoMod string `json:"goMod,omitempty"`
	// GoSum is the go.sum file content
	GoSum string `json:"goSum,omitempty"`
	// CompiledDefinitions contains the compiled CUE definitions from Go sources
	CompiledDefinitions []ElementFile `json:"compiledDefinitions,omitempty"`
}
