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

package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
)

// ComponentDefinitionSpec defines the desired state of ComponentDefinition
type ComponentDefinitionSpec struct {
	// +optional
	Version string `json:"version,omitempty"`

	// Crate names the crate this definition was published in, for example
	// "s3". It identifies a versioned definition on the spec itself, not only
	// through labels. Set it together with apiVersion, or leave both empty.
	// +optional
	Crate string `json:"crate,omitempty"`

	// APIVersion is the API line of the crate this definition belongs to, for
	// example "v1" or "v1beta2". Set it together with crate, or leave both empty.
	// +kubebuilder:validation:Pattern=`^v\d+(alpha\d+|beta\d+)?$`
	// +optional
	APIVersion string `json:"apiVersion,omitempty"`

	// Extends names a ComponentDefinition this one builds on. The parent renders
	// with the parameters this definition's template passes it in its `$super`
	// block; this definition declares parameters of its own and does not
	// inherit the parent's. It adds to what the parent renders and never
	// changes it: its output and outputs merge onto the parent's, a field the
	// parent set is changed only through `$super`, and its workload is the
	// parent's. One of the parent's outputs may be left out with
	// `$inherit: {outputs: {<name>: false}}` unless the parent marks it
	// `+required`, and a field the parent marks `+final` takes no additions.
	//
	// A DefinitionRevision may be named to pin the parent, as in
	// "webservice@v3"; an unqualified name tracks whatever is current. The
	// ancestors a render resolved are recorded in the ApplicationRevision, so an
	// application keeps rendering the same way after a parent changes.
	//
	// +optional
	Extends string `json:"extends,omitempty"`

	// Abstract marks this definition as one that may only be extended, never
	// named directly by an Application. A base that applies a platform's rules
	// is not something to use as-is, and saying so here is what makes the
	// definitions built on it the only way through.
	//
	// It is not inherited: a definition that extends an abstract one is usable
	// unless it marks itself abstract too.
	//
	// +optional
	Abstract bool `json:"abstract,omitempty"`

	// Workload is a workload type descriptor
	Workload common.WorkloadTypeDescriptor `json:"workload"`

	// ChildResourceKinds are the list of GVK of the child resources this workload generates
	ChildResourceKinds []common.ChildResourceKind `json:"childResourceKinds,omitempty"`

	// RevisionLabel indicates which label for underlying resources(e.g. pods) of this workload
	// can be used by trait to create resource selectors(e.g. label selector for pods).
	// +optional
	RevisionLabel string `json:"revisionLabel,omitempty"`

	// PodSpecPath indicates where/if this workload has K8s podSpec field
	// if one workload has podSpec, trait can do lot's of assumption such as port, env, volume fields.
	// +optional
	PodSpecPath string `json:"podSpecPath,omitempty"`

	// Status defines the custom health policy and status message for workload
	// +optional
	Status *common.Status `json:"status,omitempty"`

	// Schematic defines the data format and template of the encapsulation of the workload
	// +optional
	Schematic *common.Schematic `json:"schematic,omitempty"`

	// Extension is used for extension needs by OAM platform builders
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Extension *runtime.RawExtension `json:"extension,omitempty"`

	// Restrictions limits where this definition may be used. Absent or empty means
	// usable anywhere. A non-empty block overrides the
	// definition.oam.dev/restrict-namespaces annotation.
	// +optional
	Restrictions *common.DefinitionRestrictions `json:"restrictions,omitempty"`
}

// ComponentDefinitionStatus is the status of ComponentDefinition
type ComponentDefinitionStatus struct {
	// ConditionedStatus reflects the observed status of a resource
	condition.ConditionedStatus `json:",inline"`
	// ConfigMapRef refer to a ConfigMap which contains OpenAPI V3 JSON schema of Component parameters.
	ConfigMapRef string `json:"configMapRef,omitempty"`
	// LatestRevision of the component definition
	// +optional
	LatestRevision *common.Revision `json:"latestRevision,omitempty"`
}

// +kubebuilder:object:root=true

// ComponentDefinition is the Schema for the componentdefinitions API
// +kubebuilder:resource:scope=Namespaced,categories={oam},shortName=comp
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="WORKLOAD-KIND",type=string,JSONPath=".spec.workload.definition.kind"
// +kubebuilder:printcolumn:name="CRATE",type=string,JSONPath=".spec.crate"
// +kubebuilder:printcolumn:name="LINE",type=string,JSONPath=".spec.apiVersion"
// +kubebuilder:printcolumn:name="DESCRIPTION",type=string,JSONPath=".metadata.annotations.definition\\.oam\\.dev/description"
// +kubebuilder:printcolumn:name="AGE",type=date,JSONPath=".metadata.creationTimestamp"
// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ComponentDefinition struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ComponentDefinitionSpec   `json:"spec,omitempty"`
	Status ComponentDefinitionStatus `json:"status,omitempty"`
}

// SetConditions set condition for ComponentDefinition
func (cd *ComponentDefinition) SetConditions(c ...condition.Condition) {
	cd.Status.SetConditions(c...)
}

// GetCondition gets condition from ComponentDefinition
func (cd *ComponentDefinition) GetCondition(conditionType condition.ConditionType) condition.Condition {
	return cd.Status.GetCondition(conditionType)
}

// GetCrate returns the crate this definition was published in, or "" for a
// legacy, non-crate definition. One accessor per X-Definition kind, so a
// caller that only needs the crate identity (e.g. Form 1 resolution) does
// not need a type switch over every kind that carries one.
func (cd *ComponentDefinition) GetCrate() string { return cd.Spec.Crate }

// GetCrateAPIVersion returns the API line this definition belongs to, or ""
// for a legacy, non-crate definition.
func (cd *ComponentDefinition) GetCrateAPIVersion() string { return cd.Spec.APIVersion }

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// ComponentDefinitionList contains a list of ComponentDefinition
type ComponentDefinitionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ComponentDefinition `json:"items"`
}
