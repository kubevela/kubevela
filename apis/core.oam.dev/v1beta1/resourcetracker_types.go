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

package v1beta1

import (
	"encoding/json"
	"reflect"
	"strings"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubevela/pkg/util/compression"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	velaerr "github.com/oam-dev/kubevela/pkg/utils/errors"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// An ResourceTracker represents a tracker for track cross namespace resources
// +kubebuilder:printcolumn:name="TYPE",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="APP",type=string,JSONPath=`.metadata.labels['app\.oam\.dev\/name']`
// +kubebuilder:printcolumn:name="APP-NS",type=string,JSONPath=`.metadata.labels['app\.oam\.dev\/namespace']`
// +kubebuilder:printcolumn:name="APP-GEN",type=number,JSONPath=`.spec.applicationGeneration`
// +kubebuilder:resource:scope=Cluster,categories={oam},shortName=rt
type ResourceTracker struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec ResourceTrackerSpec `json:"spec,omitempty"`
}

// ResourceTrackerType defines the type of resourceTracker
type ResourceTrackerType string

const (
	// ResourceTrackerTypeRoot means resources in this resourceTracker will only be recycled when application is deleted
	ResourceTrackerTypeRoot = ResourceTrackerType("root")
	// ResourceTrackerTypeVersioned means resources in this resourceTracker will be recycled when this version is unused and this resource is not managed by latest RT
	ResourceTrackerTypeVersioned = ResourceTrackerType("versioned")
	// ResourceTrackerTypeComponentRevision stores all component revisions used
	ResourceTrackerTypeComponentRevision = ResourceTrackerType("component-revision")
)

// ResourceTrackerSpec define the spec of resourceTracker
type ResourceTrackerSpec struct {
	Type                  ResourceTrackerType        `json:"type,omitempty"`
	ApplicationGeneration int64                      `json:"applicationGeneration"`
	ManagedResources      []ManagedResource          `json:"managedResources,omitempty"`
	Compression           ResourceTrackerCompression `json:"compression,omitempty"`

	// UndecodedReason records why Compression could not be decoded on read, or is empty; see
	// DecodeError. It is set only by UnmarshalJSON and never serialized (json:"-", so it is in
	// no CRD schema either). It is exported because apiequality.Semantic.DeepEqual, which
	// compares specs in the controller and in controller-runtime, panics on an unexported field;
	// an undecodable spec therefore compares unequal to a decoded one.
	UndecodedReason string `json:"-"`
}

// DecodeError reports why the compressed managed resources of this tracker could not be decoded
// when it was read, or nil when they were decoded or the tracker is not compressed. Such a
// tracker reads with its compressed form kept and no managed resources, rather than failing the
// whole list or watch it arrived in, so whoever uses it must check this first: taken as is, it
// would look like a tracker that manages nothing.
func (in *ResourceTrackerSpec) DecodeError() error {
	return undecodedCompressionError("ResourceTracker", in.UndecodedReason)
}

// ResourceTrackerCompression represents the compressed components in ResourceTracker.
type ResourceTrackerCompression struct {
	compression.CompressedText `json:",inline"`
}

// MarshalJSON will encode ResourceTrackerSpec according to the compression type. If type specified,
// it will encode data to compression data.
// Note: this is not the standard json Marshal process but re-use the framework function.
func (in *ResourceTrackerSpec) MarshalJSON() ([]byte, error) {
	type Alias ResourceTrackerSpec
	tmp := &struct{ *Alias }{}

	// A tracker whose compressed form could not be decoded is written back as it was read, so an
	// update does not replace its payload with an empty list.
	if in.Compression.Type == compression.Uncompressed || in.UndecodedReason != "" {
		tmp.Alias = (*Alias)(in)
	} else {
		cpy := in.DeepCopy()
		cpy.ManagedResources = nil
		err := cpy.Compression.EncodeFrom(in.ManagedResources)
		if err != nil {
			return nil, err
		}
		tmp.Alias = (*Alias)(cpy)
	}

	return json.Marshal(tmp.Alias)
}

// UnmarshalJSON will decode ResourceTrackerSpec according to the compression type. If type specified,
// it will decode data from compression data.
// Note: this is not the standard json Unmarshal process but re-use the framework function.
func (in *ResourceTrackerSpec) UnmarshalJSON(src []byte) error {
	type Alias ResourceTrackerSpec
	tmp := &struct{ *Alias }{}
	if err := json.Unmarshal(src, tmp); err != nil {
		return err
	}

	// The decode is bounded by MaxDecompressedSpecBytes(). A failure does not fail the read: one
	// bad tracker would otherwise fail every list and watch of trackers that includes it. The
	// tracker keeps its compressed form instead, and DecodeError reports the failure.
	tmp.UndecodedReason = ""
	if tmp.Compression.Type != compression.Uncompressed {
		tmp.ManagedResources = []ManagedResource{}
		if err := decodeCompressedText(tmp.Compression.CompressedText, &tmp.ManagedResources); err != nil {
			tmp.ManagedResources = nil
			tmp.UndecodedReason = err.Error()
		} else {
			tmp.Compression.Clean()
		}
	}

	(*ResourceTrackerSpec)(tmp.Alias).DeepCopyInto(in)
	return nil
}

// ManagedResource define the resource to be managed by ResourceTracker
type ManagedResource struct {
	common.ClusterObjectReference `json:",inline"`
	common.OAMObjectReference     `json:",inline"`
	// +kubebuilder:pruning:PreserveUnknownFields
	Data *runtime.RawExtension `json:"raw,omitempty"`
	// Deleted marks the resource to be deleted
	Deleted bool `json:"deleted,omitempty"`
	// SkipGC marks the resource to skip gc
	SkipGC bool `json:"skipGC,omitempty"`
}

// Equal check if two managed resource equals
func (in *ManagedResource) Equal(r ManagedResource) bool {
	if !in.ClusterObjectReference.Equal(r.ClusterObjectReference) {
		return false
	}
	if !in.OAMObjectReference.Equal(r.OAMObjectReference) {
		return false
	}
	return reflect.DeepEqual(in.Data, r.Data)
}

// DisplayName readable name for locating resource
func (in *ManagedResource) DisplayName() string {
	s := in.Kind + " " + in.Name
	if in.Namespace != "" || in.Cluster != "" {
		s += " ("
		if in.Cluster != "" {
			s += "Cluster: " + in.Cluster
			if in.Namespace != "" {
				s += ", "
			}
		}
		if in.Namespace != "" {
			s += "Namespace: " + in.Namespace
		}
		s += ")"
	}
	return s
}

// NamespacedName namespacedName
func (in *ManagedResource) NamespacedName() types.NamespacedName {
	return types.NamespacedName{Namespace: in.Namespace, Name: in.Name}
}

// ResourceKey computes the key for managed resource, resources with the same key points to the same resource
func (in *ManagedResource) ResourceKey() string {
	group := in.GroupVersionKind().Group
	kind := in.GroupVersionKind().Kind
	cluster := in.Cluster
	if cluster == "" {
		cluster = velatypes.ClusterLocalName
	}
	return strings.Join([]string{group, kind, cluster, in.Namespace, in.Name}, "/")
}

// ComponentKey computes the key for the component which managed resource belongs to
func (in *ManagedResource) ComponentKey() string {
	return strings.Join([]string{in.Cluster, in.Component}, "/")
}

// UnmarshalTo unmarshal ManagedResource into target object
func (in *ManagedResource) UnmarshalTo(obj interface{}) error {
	if in.Data == nil || in.Data.Raw == nil {
		return velaerr.ManagedResourceHasNoDataError{}
	}
	return json.Unmarshal(in.Data.Raw, obj)
}

// ToUnstructured converts managed resource into unstructured
func (in *ManagedResource) ToUnstructured() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(in.GroupVersionKind())
	obj.SetName(in.Name)
	if in.Namespace != "" {
		obj.SetNamespace(in.Namespace)
	}
	oam.SetCluster(obj, in.Cluster)
	return obj
}

// ToUnstructuredWithData converts managed resource into unstructured and unmarshal data
func (in *ManagedResource) ToUnstructuredWithData() (*unstructured.Unstructured, error) {
	obj := in.ToUnstructured()
	if err := in.UnmarshalTo(obj); err != nil {
		if errors.Is(err, velaerr.ManagedResourceHasNoDataError{}) {
			return nil, err
		}
	}
	return obj, nil
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// ResourceTrackerList contains a list of ResourceTracker
type ResourceTrackerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ResourceTracker `json:"items"`
}

func (in *ResourceTracker) findMangedResourceIndex(mr ManagedResource) int {
	for i, _mr := range in.Spec.ManagedResources {
		if mr.ClusterObjectReference.Equal(_mr.ClusterObjectReference) {
			return i
		}
	}
	return -1
}

func newManagedResourceFromResource(rsc client.Object) ManagedResource {
	gvk := rsc.GetObjectKind().GroupVersionKind()
	return ManagedResource{
		ClusterObjectReference: common.ClusterObjectReference{
			ObjectReference: corev1.ObjectReference{
				APIVersion: gvk.GroupVersion().String(),
				Kind:       gvk.Kind,
				Name:       rsc.GetName(),
				Namespace:  rsc.GetNamespace(),
			},
			Cluster: oam.GetCluster(rsc),
		},
		OAMObjectReference: common.NewOAMObjectReferenceFromObject(rsc),
		Deleted:            false,
	}
}

// ContainsManagedResource check if resource exists in ResourceTracker
func (in *ResourceTracker) ContainsManagedResource(rsc client.Object) bool {
	mr := newManagedResourceFromResource(rsc)
	return in.findMangedResourceIndex(mr) >= 0
}

// AddManagedResource add object to managed resources, if exists, update
func (in *ResourceTracker) AddManagedResource(rsc client.Object, metaOnly bool, skipGC bool, creator string) (updated bool) {
	mr := newManagedResourceFromResource(rsc)
	mr.SkipGC = skipGC
	if !metaOnly {
		mr.Data = &runtime.RawExtension{Object: rsc}
	}
	if creator != "" {
		mr.ClusterObjectReference.Creator = creator
	}
	if idx := in.findMangedResourceIndex(mr); idx >= 0 {
		if reflect.DeepEqual(in.Spec.ManagedResources[idx], mr) {
			return false
		}
		in.Spec.ManagedResources[idx] = mr
	} else {
		in.Spec.ManagedResources = append(in.Spec.ManagedResources, mr)
	}
	return true
}

// AddManagedResources records rscs, returning whether any record changed. It indexes the
// tracker once rather than searching it per resource, which matters for an owner with many
// resources: a tracker holds one record per resource per cluster.
func (in *ResourceTracker) AddManagedResources(rscs []client.Object, metaOnly bool, skipGC bool, creator string) (updated bool) {
	index := make(map[string]int, len(in.Spec.ManagedResources))
	for i, mr := range in.Spec.ManagedResources {
		index[managedResourceKey(mr.ClusterObjectReference)] = i
	}
	for _, rsc := range rscs {
		mr := newManagedResourceFromResource(rsc)
		mr.SkipGC = skipGC
		if !metaOnly {
			mr.Data = &runtime.RawExtension{Object: rsc}
		}
		if creator != "" {
			mr.ClusterObjectReference.Creator = creator
		}
		key := managedResourceKey(mr.ClusterObjectReference)
		if i, found := index[key]; found {
			if reflect.DeepEqual(in.Spec.ManagedResources[i], mr) {
				continue
			}
			in.Spec.ManagedResources[i] = mr
		} else {
			index[key] = len(in.Spec.ManagedResources)
			in.Spec.ManagedResources = append(in.Spec.ManagedResources, mr)
		}
		updated = true
	}
	return updated
}

// managedResourceKey identifies a recorded resource by the fields ClusterObjectReference.Equal
// compares, so indexing by it and searching with Equal find the same record.
func managedResourceKey(ref common.ClusterObjectReference) string {
	// NUL separates: an APIVersion carries a slash, so joining on one could run two fields
	// together into the same key.
	return strings.Join([]string{ref.APIVersion, ref.Kind, ref.Name, ref.Namespace, string(ref.UID), ref.Creator, ref.Cluster}, "\x00")
}

// DeleteManagedResource if remove flag is on, it will remove the object from recorded resources.
// otherwise, it will mark the object as deleted instead of removing it
// workflow   stage: resources are marked as deleted (and execute the deletion action)
// state-keep stage: resources marked as deleted and successfully deleted will be removed from resourcetracker
func (in *ResourceTracker) DeleteManagedResource(rsc client.Object, remove bool) (updated bool) {
	gvk := rsc.GetObjectKind().GroupVersionKind()
	mr := ManagedResource{
		ClusterObjectReference: common.ClusterObjectReference{
			ObjectReference: corev1.ObjectReference{
				APIVersion: gvk.GroupVersion().String(),
				Kind:       gvk.Kind,
				Name:       rsc.GetName(),
				Namespace:  rsc.GetNamespace(),
			},
			Cluster: oam.GetCluster(rsc),
		},
		Deleted: true,
	}
	if idx := in.findMangedResourceIndex(mr); idx >= 0 {
		if remove {
			in.Spec.ManagedResources = append(in.Spec.ManagedResources[:idx], in.Spec.ManagedResources[idx+1:]...)
		} else {
			if reflect.DeepEqual(in.Spec.ManagedResources[idx], mr) {
				return false
			}
			in.Spec.ManagedResources[idx] = mr
		}
	} else {
		if !remove {
			in.Spec.ManagedResources = append(in.Spec.ManagedResources, mr)
		}
	}
	return true
}
