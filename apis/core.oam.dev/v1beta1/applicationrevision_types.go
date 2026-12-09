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
	"encoding/json"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/kubevela/pkg/util/compression"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
)

// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// ApplicationRevisionSpec is the spec of ApplicationRevision
type ApplicationRevisionSpec struct {
	// ApplicationRevisionCompressibleFields represents all the fields that can be compressed.
	ApplicationRevisionCompressibleFields `json:",inline"`

	// Compression represents the compressed components in apprev in base64 (if compression is enabled).
	Compression ApplicationRevisionCompression `json:"compression,omitempty"`

	// UndecodedReason records why Compression could not be decoded on read, or is empty; see
	// DecodeError. It is set only by UnmarshalJSON and never serialized (json:"-", so it is in
	// no CRD schema either). It is exported because apiequality.Semantic.DeepEqual, which
	// compares specs in the controller and in controller-runtime, panics on an unexported field;
	// an undecodable spec therefore compares unequal to a decoded one.
	UndecodedReason string `json:"-"`
}

// DecodeError reports why the compressed fields of this revision could not be decoded when it
// was read, or nil when they were decoded or the revision is not compressed. Such a revision
// reads with its compressed form kept and its compressible fields empty, rather than failing the
// whole list or watch it arrived in, so whoever uses it must check this first.
func (apprev *ApplicationRevisionSpec) DecodeError() error {
	return undecodedCompressionError("ApplicationRevision", apprev.UndecodedReason)
}

// ApplicationRevisionCompressibleFields represents all the fields that can be compressed.
// So we can better organize them and compress only the compressible fields.
type ApplicationRevisionCompressibleFields struct {
	// Application records the snapshot of the created/modified Application
	Application Application `json:"application"`

	// ComponentDefinitions records the snapshot of the componentDefinitions related with the created/modified Application
	ComponentDefinitions map[string]*ComponentDefinition `json:"componentDefinitions,omitempty"`

	// WorkloadDefinitions records the snapshot of the workloadDefinitions related with the created/modified Application
	WorkloadDefinitions map[string]WorkloadDefinition `json:"workloadDefinitions,omitempty"`

	// TraitDefinitions records the snapshot of the traitDefinitions related with the created/modified Application
	TraitDefinitions map[string]*TraitDefinition `json:"traitDefinitions,omitempty"`

	// PolicyDefinitions records the snapshot of the PolicyDefinitions related with the created/modified Application
	PolicyDefinitions map[string]PolicyDefinition `json:"policyDefinitions,omitempty"`

	// PolicyVersions records version metadata for each policy (which DefinitionRevision was used)
	// Key is the policy name (same as PolicyDefinitions keys)
	// +optional
	PolicyVersions map[string]PolicyVersionMetadata `json:"policyVersions,omitempty"`

	// WorkflowStepDefinitions records the snapshot of the WorkflowStepDefinitions related with the created/modified Application
	WorkflowStepDefinitions map[string]*WorkflowStepDefinition `json:"workflowStepDefinitions,omitempty"`

	// SourceDefinitions records the snapshot of the SourceDefinitions related with the created/modified Application
	SourceDefinitions map[string]*SourceDefinition `json:"sourceDefinitions,omitempty"`

	// Policies records the external policies
	Policies map[string]v1alpha1.Policy `json:"policies,omitempty"`

	// Workflow records the external workflow
	Workflow *wfTypesv1alpha1.Workflow `json:"workflow,omitempty"`

	// ReferredObjects records the referred objects used in the ref-object typed components
	// +kubebuilder:pruning:PreserveUnknownFields
	ReferredObjects []common.ReferredObject `json:"referredObjects,omitempty"`
}

// ApplicationRevisionCompression represents the compressed components in apprev in base64.
type ApplicationRevisionCompression struct {
	compression.CompressedText `json:",inline"`
}

// MarshalJSON serves the same purpose as the one in ResourceTrackerSpec.
func (apprev *ApplicationRevisionSpec) MarshalJSON() ([]byte, error) {
	type Alias ApplicationRevisionSpec
	tmp := &struct {
		*Alias
	}{}

	// A revision whose compressed form could not be decoded is written back as it was read, so
	// an update does not replace its payload with the empty fields it decoded to.
	if apprev.Compression.Type == compression.Uncompressed || apprev.UndecodedReason != "" {
		tmp.Alias = (*Alias)(apprev)
	} else {
		cpy := apprev.DeepCopy()
		err := cpy.Compression.EncodeFrom(cpy.ApplicationRevisionCompressibleFields)
		cpy.ApplicationRevisionCompressibleFields = ApplicationRevisionCompressibleFields{
			// Application needs to have components.
			Application: Application{Spec: ApplicationSpec{Components: []common.ApplicationComponent{}}},
		}
		if err != nil {
			return nil, err
		}
		tmp.Alias = (*Alias)(cpy)
	}

	return json.Marshal(tmp.Alias)
}

// UnmarshalJSON serves the same purpose as the one in ResourceTrackerSpec.
func (apprev *ApplicationRevisionSpec) UnmarshalJSON(data []byte) error {
	type Alias ApplicationRevisionSpec
	tmp := &struct {
		*Alias
	}{}

	if err := json.Unmarshal(data, tmp); err != nil {
		return err
	}

	// The decode is bounded by MaxDecompressedSpecBytes(). A failure does not fail the read: one
	// bad revision would otherwise fail every list and watch of revisions that includes it. The
	// revision keeps its compressed form instead, and DecodeError reports the failure.
	tmp.UndecodedReason = ""
	if tmp.Compression.Type != compression.Uncompressed {
		if err := decodeCompressedText(tmp.Compression.CompressedText, &tmp.ApplicationRevisionCompressibleFields); err != nil {
			tmp.ApplicationRevisionCompressibleFields = ApplicationRevisionCompressibleFields{}
			tmp.UndecodedReason = err.Error()
		} else {
			tmp.Compression.Clean()
		}
	}

	(*ApplicationRevisionSpec)(tmp.Alias).DeepCopyInto(apprev)
	return nil
}

// ApplicationRevisionStatus is the status of ApplicationRevision
type ApplicationRevisionStatus struct {
	// Succeeded records if the workflow finished running with success
	Succeeded bool `json:"succeeded"`
	// Workflow the running status of the workflow
	Workflow *common.WorkflowStatus `json:"workflow,omitempty"`
	// Record the context values to the revision.
	WorkflowContext map[string]string `json:"workflowContext,omitempty"`
}

// +kubebuilder:object:root=true

// ApplicationRevision is the Schema for the ApplicationRevision API
// +kubebuilder:storageversion
// +kubebuilder:resource:categories={oam},shortName=apprev
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="AGE",type=date,JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="PUBLISH_VERSION",type=string,JSONPath=`.metadata.annotations['app\.oam\.dev\/publishVersion']`
// +kubebuilder:printcolumn:name="SUCCEEDED",type=string,JSONPath=`.status.succeeded`
// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ApplicationRevision struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ApplicationRevisionSpec   `json:"spec,omitempty"`
	Status ApplicationRevisionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ApplicationRevisionList contains a list of ApplicationRevision
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ApplicationRevisionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ApplicationRevision `json:"items"`
}

// PolicyVersionMetadata records version information for a PolicyDefinition used in an ApplicationRevision
// This helps users identify which DefinitionRevision was selected when the ApplicationRevision was created
type PolicyVersionMetadata struct {
	// DefinitionRevisionName is the DefinitionRevision resource name if versioned (e.g. "my-policy-v3")
	// Empty if the policy used latest PolicyDefinition (no @version specified)
	// +optional
	DefinitionRevisionName string `json:"definitionRevisionName,omitempty"`

	// Revision is the revision number from the DefinitionRevision (e.g. 3)
	// +optional
	Revision int64 `json:"revision,omitempty"`

	// RevisionHash is the hash of the PolicyDefinition template
	// This is the definitive proof of exactly what template was used
	// +optional
	RevisionHash string `json:"revisionHash,omitempty"`
}
