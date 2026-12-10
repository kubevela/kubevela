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

package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// SpokeClusterMode is the lifecycle mode of a SpokeCluster.
type SpokeClusterMode string

const (
	// SpokeClusterModeConnect attaches and observes an existing cluster.
	SpokeClusterModeConnect SpokeClusterMode = "connect"
	// SpokeClusterModeProvision creates the cluster from a blueprint.
	SpokeClusterModeProvision SpokeClusterMode = "provision"
	// SpokeClusterModeAdopt imports an externally provisioned cluster.
	SpokeClusterModeAdopt SpokeClusterMode = "adopt"
)

// CredentialType keys the discriminated credential union.
type CredentialType string

const (
	// CredentialTypeKubeconfig connects via a kubeconfig held in a Secret.
	CredentialTypeKubeconfig CredentialType = "kubeconfig"
	// CredentialTypeCredentialProvider connects through a credential provider
	// that cluster-gateway calls on request. No credential is stored on the hub.
	CredentialTypeCredentialProvider CredentialType = "credentialProvider"
)

// ConnectionState is the observed connectivity state of the spoke.
type ConnectionState string

const (
	// ConnectionStateConnected means the hub reached the spoke API server.
	ConnectionStateConnected ConnectionState = "Connected"
	// ConnectionStateDisconnected means the last probe failed.
	ConnectionStateDisconnected ConnectionState = "Disconnected"
	// ConnectionStateUnknown means the spoke has not yet been probed.
	ConnectionStateUnknown ConnectionState = "Unknown"
)

// SpokeDeletionPolicy controls what happens to a connected spoke's registration
// when its SpokeCluster is deleted.
type SpokeDeletionPolicy string

const (
	// SpokeDeletionPolicyDetach removes the hub-side registration on delete.
	SpokeDeletionPolicyDetach SpokeDeletionPolicy = "detach"
	// SpokeDeletionPolicyOrphan leaves the registration in place on delete.
	SpokeDeletionPolicyOrphan SpokeDeletionPolicy = "orphan"
)

// SpokeCluster status condition types. The reconcile loop sets all four; the constants live
// here so every consumer, controller, CLI and test alike, shares one spelling.
const (
	// SpokeClusterConditionRegistered is true once the hub-side registration exists.
	SpokeClusterConditionRegistered = "Registered"
	// SpokeClusterConditionCredentialValid is true once the credential materialized.
	SpokeClusterConditionCredentialValid = "CredentialValid"
	// SpokeClusterConditionConnected is true once the hub reached the spoke.
	SpokeClusterConditionConnected = "Connected"
	// SpokeClusterConditionInfoSynced is true once cluster inventory was discovered.
	SpokeClusterConditionInfoSynced = "InfoSynced"
)

// SpokeClusterSpec is the desired state of a managed cluster on the hub.
type SpokeClusterSpec struct {
	// Mode is the cluster lifecycle mode. Defaults to connect when unset.
	// +kubebuilder:validation:Enum=connect;provision;adopt
	// +kubebuilder:default=connect
	// +optional
	Mode SpokeClusterMode `json:"mode,omitempty"`

	// Credential is the hub-to-spoke connectivity credential, a discriminated
	// union keyed by type.
	Credential CredentialSpec `json:"credential"`

	// ProbeIntervalSeconds is how often the hub probes the spoke for reachability.
	// +optional
	// +kubebuilder:default=30
	// +kubebuilder:validation:Minimum=10
	// +kubebuilder:validation:Maximum=600
	ProbeIntervalSeconds int32 `json:"probeIntervalSeconds,omitempty"`

	// ProbeTimeoutSeconds is the per-probe timeout.
	// +optional
	// +kubebuilder:default=10
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=120
	ProbeTimeoutSeconds int32 `json:"probeTimeoutSeconds,omitempty"`

	// DeletionPolicy controls the fate of the hub-side registration on delete.
	// +optional
	// +kubebuilder:validation:Enum=detach;orphan
	// +kubebuilder:default=detach
	DeletionPolicy SpokeDeletionPolicy `json:"deletionPolicy,omitempty"`

	// InfraProvisioning references the shared cloud infrastructure the hub
	// reconciles against cloud APIs before the cluster is dispatched to (VPC,
	// IAM, DNS, and cluster creation when mode is provision).
	//
	// Phase 2 stub: defined so the schema is forward-compatible. No Phase 1
	// controller reconciles it. Rejected in connect mode by both the CRD's CEL
	// rules and the admission webhook, because provisioning infrastructure is
	// what mode: provision is for, and accepting the field would imply the hub
	// was going to act on it.
	// +optional
	InfraProvisioning *InfraProvisioning `json:"infraProvisioning,omitempty"`

	// BlueprintRef references the ClusterBlueprint revision to dispatch to the
	// cluster.
	//
	// Phase 2 stub: accepted by admission and ignored. No Phase 1 controller
	// dispatches it.
	// +optional
	BlueprintRef *BlueprintReference `json:"blueprintRef,omitempty"`

	// RolloutStrategyRef references the ClusterRolloutStrategy that gates when a
	// new blueprint revision is dispatched to the cluster.
	//
	// Phase 2 stub: accepted by admission and ignored. No Phase 1 controller
	// reads it.
	// +optional
	RolloutStrategyRef *BlueprintReference `json:"rolloutStrategyRef,omitempty"`
}

// InfraProvisioning is the hub-reconciled shared cloud infrastructure for a
// SpokeCluster. It is applied on the hub against cloud APIs before any blueprint
// is dispatched to the spoke, and shared outputs are consumed by every
// SpokeCluster that references the same blueprint.
//
// Phase 2 stub: only the blueprint reference is modeled; provisioning behaviour
// and shared-output consumption arrive with the dispatch controller.
type InfraProvisioning struct {
	// BlueprintRef references the ClusterBlueprint that describes the shared
	// infrastructure to reconcile on the hub.
	// +optional
	BlueprintRef *BlueprintReference `json:"blueprintRef,omitempty"`
}

// BlueprintReference points at a KubeVela cluster-infrastructure object by name
// and an optional immutable revision. Blueprints are immutable once published,
// so revision pins an exact version to dispatch; leaving it empty tracks the
// object by name. It is the shared reference shape for the Phase 2 dispatch and
// rollout fields (blueprintRef, rolloutStrategyRef, and the blueprint references
// on Cluster), so a name-only consumer just omits revision.
type BlueprintReference struct {
	// Name of the referenced object.
	Name string `json:"name"`

	// Revision pins an immutable revision of the referenced object.
	// +optional
	Revision string `json:"revision,omitempty"`
}

// CredentialSpec is a discriminated union of hub-to-spoke credentials keyed by
// Type. Exactly one arm must be set.
//
// The union is enforced here, in the schema, as well as in the validating
// webhook. That is deliberate rather than redundant: the webhook can be turned
// off, and an install where vela-cluster-core manages the webhook certificate
// admits with failurePolicy Ignore until its webhook server serves, so without these rules a spec whose arm does not
// match its type is stored and only reported later by the controller as SpecInvalid, which
// makes kubectl apply look like it succeeded. Each rule names the arm the type
// requires and forbids the other in one expression, so a mismatched or missing
// arm is one error rather than several.
// +kubebuilder:validation:XValidation:rule="self.type != 'kubeconfig' || (has(self.kubeconfig) && !has(self.credentialProvider))",message="when type is 'kubeconfig', the kubeconfig arm is required and credentialProvider must not be set"
// +kubebuilder:validation:XValidation:rule="self.type != 'credentialProvider' || (has(self.credentialProvider) && !has(self.kubeconfig))",message="when type is 'credentialProvider', the credentialProvider arm is required and kubeconfig must not be set"
type CredentialSpec struct {
	// Type selects the credential arm.
	// +kubebuilder:validation:Enum=kubeconfig;credentialProvider
	Type CredentialType `json:"type"`

	// Kubeconfig holds a reference to a kubeconfig Secret.
	// +optional
	Kubeconfig *KubeconfigCredential `json:"kubeconfig,omitempty"`

	// CredentialProvider names a credential provider and carries its config.
	// +optional
	CredentialProvider *CredentialProviderCredential `json:"credentialProvider,omitempty"`
}

// CredentialProviderCredential connects to a spoke through a credential
// provider: a pod that cluster-gateway asks for a credential when it proxies a
// request. The hub stores the provider name and the config, never a credential.
//
// The schema checks only the envelope. The config is checked against the
// schema in the provider's registration by the admission webhook, by
// cluster-gateway, and by the provider itself on every request.
// +kubebuilder:validation:XValidation:rule="self.name != 'kubeconfig'",message="kubeconfig is reserved and cannot be a credential provider name; use type kubeconfig instead"
type CredentialProviderCredential struct {
	// Name is the provider to use, for example aws. It is a DNS label; it is
	// valid when a provider with that name is registered with cluster-gateway.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// Config is the provider's own configuration for this spoke. Its fields
	// are defined by the provider, not by this API. It is merged over the
	// configFrom sources, so a key set here wins.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Type=object
	// +optional
	Config *runtime.RawExtension `json:"config,omitempty"`

	// ConfigFrom lists objects in the SpokeCluster's namespace whose values
	// hold provider config. They are merged in list order, then config is
	// merged over them. Each source is read on every admission and every
	// reconcile, so the list is bounded.
	// +kubebuilder:validation:MaxItems=16
	// +optional
	ConfigFrom []ConfigSource `json:"configFrom,omitempty"`
}

// ConfigSource is one source of provider config. Exactly one reference is set.
// +kubebuilder:validation:XValidation:rule="has(self.configMapRef) != has(self.secretRef)",message="exactly one of configMapRef and secretRef must be set"
type ConfigSource struct {
	// ConfigMapRef reads the config from a ConfigMap key.
	// +optional
	ConfigMapRef *ConfigKeyRef `json:"configMapRef,omitempty"`

	// SecretRef reads the config from a Secret key.
	// +optional
	SecretRef *ConfigKeyRef `json:"secretRef,omitempty"`
}

// ConfigKeyRef references a key of a ConfigMap or Secret in the SpokeCluster's
// namespace. The value under the key is a JSON or YAML object.
type ConfigKeyRef struct {
	// Name is the object name.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Key is the data key. Defaults to "config".
	// +kubebuilder:default=config
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Key string `json:"key,omitempty"`
}

// KubeconfigCredential connects to the spoke via a kubeconfig held in a Secret.
type KubeconfigCredential struct {
	// SecretRef points at the Secret holding the kubeconfig.
	SecretRef SecretKeyRef `json:"secretRef"`
}

// SecretKeyRef references a key within a Secret.
type SecretKeyRef struct {
	// Name is the Secret name.
	Name string `json:"name"`

	// Namespace is the Secret namespace. If set, it must match the
	// SpokeCluster namespace. The admission webhook rejects any other
	// value. Omit it to use the SpokeCluster's namespace.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Key is the data key within the Secret. Defaults to "kubeconfig".
	// +optional
	Key string `json:"key,omitempty"`
}

// SpokeClusterStatus is the observed state of a managed cluster.
type SpokeClusterStatus struct {
	// ObservedGeneration is the most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Connection is the observed connectivity state.
	// +kubebuilder:validation:Enum=Connected;Disconnected;Unknown
	// +optional
	Connection ConnectionState `json:"connection,omitempty"`

	// Conditions is the list of standard Kubernetes conditions.
	// +optional
	// +patchMergeKey=type
	// +patchStrategy=merge
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// ClusterInfo is the discovered inventory of the spoke.
	// +optional
	ClusterInfo *SpokeClusterInfo `json:"clusterInfo,omitempty"`

	// LastProbeTime is when the hub last wrote a probe observation into status.
	// Healthy passes refresh it at most every five minutes so the LAST PROBE
	// column stays recent without an etcd write on every probe interval.
	// Probe failures (Connected=False, ProbeFailed) update it on every observed
	// probe. Pre-probe failures (credential or register) flip connection via
	// markConnectionUnobserved without advancing LastProbeTime.
	// +optional
	LastProbeTime *metav1.Time `json:"lastProbeTime,omitempty"`

	// Cloud is the spoke's control plane as the cloud sees it, for a provider
	// spoke. cluster-gateway shows the last DescribeCluster answer on the
	// ClusterGateway object, and the controller copies it here at each
	// inventory pass; it never calls the cloud itself. It is unset for a
	// kubeconfig spoke and until cluster-gateway has an answer to show.
	// +optional
	Cloud *SpokeClusterCloudStatus `json:"cloud,omitempty"`

	// DispatchedRevision is the blueprint revision the hub last dispatched to the
	// spoke. The dispatch controller advances a spoke when this differs from
	// spec.blueprintRef.revision.
	//
	// Phase 2 stub: written by the dispatch controller once blueprint dispatch is
	// built; empty in connect-only Phase 1.
	// +optional
	DispatchedRevision string `json:"dispatchedRevision,omitempty"`

	// Health is the spoke's blueprint health, pulled from the spoke Cluster on
	// demand while connected. The spoke never pushes it to the hub.
	//
	// Phase 2 stub: populated once blueprint dispatch and spoke-side health
	// aggregation exist; nil in connect-only Phase 1.
	// +optional
	Health *SpokeClusterHealth `json:"health,omitempty"`
}

// SpokeCloudPhase is the state of a spoke's control plane as the cloud reports it.
// +kubebuilder:validation:Enum=Ready;Updating;Degraded;Unavailable;Unknown
type SpokeCloudPhase string

const (
	// SpokeCloudPhaseReady means the control plane is active.
	SpokeCloudPhaseReady SpokeCloudPhase = "Ready"
	// SpokeCloudPhaseUpdating means the cloud is changing the control plane, for
	// example during a version upgrade.
	SpokeCloudPhaseUpdating SpokeCloudPhase = "Updating"
	// SpokeCloudPhaseDegraded means the control plane failed or has a health issue
	// of severity Error.
	SpokeCloudPhaseDegraded SpokeCloudPhase = "Degraded"
	// SpokeCloudPhaseUnavailable means the control plane is being created or deleted.
	SpokeCloudPhaseUnavailable SpokeCloudPhase = "Unavailable"
	// SpokeCloudPhaseUnknown means the provider could not map the cloud's status.
	SpokeCloudPhaseUnknown SpokeCloudPhase = "Unknown"
)

// SpokeClusterCloudStatus is the cloud's view of a spoke's control plane, as
// cluster-gateway last received it from the credential provider.
type SpokeClusterCloudStatus struct {
	// Phase is one of Ready, Updating, Degraded, Unavailable or Unknown.
	// +optional
	Phase SpokeCloudPhase `json:"phase,omitempty"`

	// Version is the control plane version as the cloud reports it.
	// +optional
	Version string `json:"version,omitempty"`

	// Issues the cloud reports for the control plane.
	// +optional
	// +kubebuilder:validation:MaxItems=20
	Issues []SpokeClusterCloudIssue `json:"issues,omitempty"`

	// ObservedAt is when the cloud observed this status.
	// +optional
	ObservedAt *metav1.Time `json:"observedAt,omitempty"`
}

// SpokeClusterCloudIssue is one issue the cloud reports for a spoke's control plane.
type SpokeClusterCloudIssue struct {
	// Code is the cloud's issue code.
	// +optional
	Code string `json:"code,omitempty"`

	// Message describes the issue.
	// +optional
	Message string `json:"message,omitempty"`

	// Severity is Error or Warning.
	// +optional
	// +kubebuilder:validation:Enum=Error;Warning
	Severity string `json:"severity,omitempty"`
}

// SpokeClusterHealth is the blueprint health the hub pulls from the spoke
// Cluster on demand. It summarizes how many of the dispatched blueprint's planes
// are healthy at the time of the last pull.
//
// Phase 2 stub: no controller pulls this in Phase 1.
type SpokeClusterHealth struct {
	// Status is the aggregate blueprint health of the spoke (for example Healthy
	// or Degraded).
	// +optional
	Status string `json:"status,omitempty"`

	// PlanesHealthy is the number of blueprint planes reporting healthy.
	// +optional
	PlanesHealthy int `json:"planesHealthy,omitempty"`

	// PlanesTotal is the total number of blueprint planes on the spoke.
	// +optional
	PlanesTotal int `json:"planesTotal,omitempty"`

	// LastPulledAt is when the hub last pulled health from the spoke.
	// +optional
	LastPulledAt *metav1.Time `json:"lastPulledAt,omitempty"`
}

// SpokeClusterInfo is the discovered inventory of a managed cluster. Every field
// except apiServerEndpoint is read from the spoke API server through the
// cluster-gateway proxy.
type SpokeClusterInfo struct {
	// ClusterID is the UID of the spoke's kube-system namespace. A change for the
	// same SpokeCluster means the endpoint now reaches a different cluster.
	// +optional
	ClusterID string `json:"clusterID,omitempty"`

	// KubernetesVersion is the spoke API server version.
	// +optional
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`

	// Platform is the discovered cluster flavour (eks, gke, aks, kind, k3s).
	// +optional
	Platform string `json:"platform,omitempty"`

	// Region is the cloud region the spoke runs in.
	// +optional
	Region string `json:"region,omitempty"`

	// Nodes summarizes the spoke's nodes.
	// +optional
	Nodes *SpokeNodesInfo `json:"nodes,omitempty"`

	// CPU is the spoke's CPU, summed over its nodes.
	// +optional
	CPU *SpokeResourceInfo `json:"cpu,omitempty"`

	// Memory is the spoke's memory, summed over its nodes.
	// +optional
	Memory *SpokeResourceInfo `json:"memory,omitempty"`

	// Pods counts the spoke's running pods and pod slots.
	// +optional
	Pods *SpokePodsInfo `json:"pods,omitempty"`

	// APIServerEndpoint is the spoke API server endpoint.
	// +optional
	APIServerEndpoint string `json:"apiServerEndpoint,omitempty"`

	// LatencyMillis is the last observed hub-to-spoke round-trip latency.
	// +optional
	LatencyMillis int64 `json:"latencyMillis,omitempty"`

	// LastSyncedTime is when this inventory was last discovered successfully.
	//
	// It advances only on a successful discovery, so it does not move while the spoke is
	// unreachable (discovery is skipped) or while discovery is failing. That is what makes
	// it the field to read for staleness: the InfoSynced condition's lastTransitionTime
	// records when discovery first started succeeding, not when it last did.
	// status.lastProbeTime is refreshed on a coarser cadence (see probeHeartbeatInterval).
	// +optional
	LastSyncedTime *metav1.Time `json:"lastSyncedTime,omitempty"`
}

// SpokeNodesInfo summarizes the nodes of a spoke. The maps count nodes per value.
type SpokeNodesInfo struct {
	// Total is the number of nodes.
	Total int `json:"total"`

	// Ready is the number of nodes whose Ready condition is True.
	Ready int `json:"ready"`

	// ByZone counts nodes per topology.kubernetes.io/zone label. Nodes without
	// the label are not counted.
	// +optional
	ByZone map[string]int `json:"byZone,omitempty"`

	// ByOSArch counts nodes per operating system and architecture, as os/arch.
	// +optional
	ByOSArch map[string]int `json:"byOSArch,omitempty"`

	// KubeletVersions counts nodes per kubelet version.
	// +optional
	KubeletVersions map[string]int `json:"kubeletVersions,omitempty"`

	// ContainerRuntimes counts nodes per container runtime version.
	// +optional
	ContainerRuntimes map[string]int `json:"containerRuntimes,omitempty"`
}

// SpokeResourceInfo is one resource summed over a spoke's nodes.
type SpokeResourceInfo struct {
	// Capacity is the sum of the nodes' status.capacity.
	// +optional
	Capacity string `json:"capacity,omitempty"`

	// Allocatable is the sum of the nodes' status.allocatable.
	// +optional
	Allocatable string `json:"allocatable,omitempty"`

	// Usage is the sum of the nodes' usage from metrics.k8s.io. Empty when the
	// metrics API is not available on the spoke.
	// +optional
	Usage string `json:"usage,omitempty"`

	// UsagePercent is usage divided by allocatable, in percent, rounded down.
	// +optional
	UsagePercent *int `json:"usagePercent,omitempty"`
}

// SpokePodsInfo counts pods on a spoke.
type SpokePodsInfo struct {
	// Running is the number of pods in phase Running.
	Running int `json:"running"`

	// Allocatable is the sum of the nodes' allocatable pod slots.
	Allocatable int `json:"allocatable"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories={oam},shortName=spc
// +kubebuilder:printcolumn:name="MODE",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="VERSION",type=string,JSONPath=`.status.clusterInfo.kubernetesVersion`
// +kubebuilder:printcolumn:name="READY",type=integer,JSONPath=`.status.clusterInfo.nodes.ready`
// +kubebuilder:printcolumn:name="NODES",type=integer,JSONPath=`.status.clusterInfo.nodes.total`
// +kubebuilder:printcolumn:name="CPU%",type=integer,JSONPath=`.status.clusterInfo.cpu.usagePercent`
// +kubebuilder:printcolumn:name="MEM%",type=integer,JSONPath=`.status.clusterInfo.memory.usagePercent`
// +kubebuilder:printcolumn:name="PLATFORM",type=string,JSONPath=`.status.clusterInfo.platform`
// +kubebuilder:printcolumn:name="STATUS",type=string,JSONPath=`.status.connection`
// +kubebuilder:printcolumn:name="AGE",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="REGION",type=string,JSONPath=`.status.clusterInfo.region`,priority=1
// +kubebuilder:printcolumn:name="ENDPOINT",type=string,JSONPath=`.status.clusterInfo.apiServerEndpoint`,priority=1
// +kubebuilder:printcolumn:name="CPU USED",type=string,JSONPath=`.status.clusterInfo.cpu.usage`,priority=1
// +kubebuilder:printcolumn:name="CPU",type=string,JSONPath=`.status.clusterInfo.cpu.allocatable`,priority=1
// +kubebuilder:printcolumn:name="MEM USED",type=string,JSONPath=`.status.clusterInfo.memory.usage`,priority=1
// +kubebuilder:printcolumn:name="MEMORY",type=string,JSONPath=`.status.clusterInfo.memory.allocatable`,priority=1
// +kubebuilder:printcolumn:name="LATENCY",type=integer,JSONPath=`.status.clusterInfo.latencyMillis`,priority=1
// +kubebuilder:printcolumn:name="SYNCED",type=date,JSONPath=`.status.clusterInfo.lastSyncedTime`,priority=1
// +kubebuilder:printcolumn:name="AUTH",type=string,JSONPath=`.spec.credential.type`,priority=1
// +kubebuilder:printcolumn:name="CLOUD",type=string,JSONPath=`.status.cloud.phase`,priority=1
// +kubebuilder:printcolumn:name="LAST PROBE",type=date,JSONPath=`.status.lastProbeTime`,priority=1
// +kubebuilder:validation:XValidation:rule="self.metadata.name != 'local'",message="name must not be the reserved local cluster name"
// +kubebuilder:validation:XValidation:rule="!self.metadata.name.startsWith('cluster-credential-provider-')",message="name must not start with cluster-credential-provider-, which is reserved for credential provider registrations"
// +kubebuilder:validation:XValidation:rule="self.spec.mode == 'connect'",message="mode must be 'connect' in Phase 1 (provision and adopt are not supported yet)"
// +kubebuilder:validation:XValidation:rule="self.spec.mode != 'connect' || !has(self.spec.infraProvisioning)",message="infraProvisioning is not supported in connect mode (Phase 2)"
// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// SpokeCluster is the first-class hub representation of one managed cluster. A
// cluster acting as a hub for downstream clusters can hold SpokeCluster
// objects at any level of the tree.
type SpokeCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SpokeClusterSpec   `json:"spec,omitempty"`
	Status SpokeClusterStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// SpokeClusterList contains a list of SpokeCluster.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type SpokeClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []SpokeCluster `json:"items"`
}
