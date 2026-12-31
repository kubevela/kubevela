# KEP-2.1 implementation: the `core.oam.dev/v1alpha1` Component API

The [README](README.md) is the design. This file is the build reference for the part of it that is built: the `Component`
kind, its CRD, its payload Secret, how a Component is named and indexed, and what its status means. Every fact here is
taken from the code on `feat/component-dispatch` and its tests. Where the README says something else, it is listed in
[Differences from the design](#differences-from-the-design).

Component dispatch is a concept with a working prototype. Nothing here is a release commitment.

## Status

| Part | State |
| --- | --- |
| `Component` kind in `core.oam.dev/v1alpha1`, namespaced, status subresource | Built |
| CRD `components.core.oam.dev`: CEL rule, printer columns, validation markers | Built |
| Payload Secret, format `gzip+json/v1`, 900KiB cap | Built |
| Resource index (`spec.resources`) with roles, definitions and sha256 | Built |
| Component naming (readable parts, 8 hex hash, `-cp` for the hub control-plane Component) | Built |
| Spec signature (Ed25519 over namespace, name and canonical spec) | Built (keys and trust are KEP-2.5) |
| `spec.requester` | Built |
| `spec.postRender` (PostDispatch traits rendered by vela-agent) | Built |
| `spec.observe`, `status.observed`, `status.sealedObserved`, `status.sealedWith` | Built |
| Stage conditions and the kstatus summary (`Ready`, `Reconciling`, `Stalled`) | Built |
| `status.resources` and tools listing a dispatched Application from it | Built |
| `status.signature` (vela-agent's signature over its status, for `--dispatch-only` clusters) | Built |
| Producer-only admission webhook for Components | Built |
| Payload encrypted to a key vela-agent holds, carried in `spec.payload` (for OCM and pull) | Proposed |
| `core.oam.dev/v2alpha1` definitions (`ComponentDefinition`, `TraitDefinition`, `WorkflowStepDefinition` restructured) | Proposed, nothing built |
| Directory and blueprint authoring (`metadata.cue`, `variables.cue`, `outputs.cue`, `spec.source`, `spec.inline`) | Proposed, nothing built |
| Unified `outputs: []` with `type: component` and `statusPaths` | Proposed, nothing built |
| Behaviour annotations `component.oam.dev/apply-strategy`, `ownership`, `gc-strategy` | Proposed, nothing built (apply options are `spec.apply` fields) |
| `isHealthy` and `exports` over `context.status` | Proposed, nothing built (health uses today's `healthPolicy`) |
| Users creating Components directly | Not built: only producers may write a spec |
| Terraform components | Refused at dispatch |

## Files

Build in this order. Paths are from the repo root.

| Order | File | What it is for |
| --- | --- | --- |
| 1 | `apis/core.oam.dev/v1alpha1/component_object_types.go` | The Go types, markers and CEL rule |
| 1 | `apis/core.oam.dev/v1alpha1/register.go` | Registers `Component`/`ComponentList`; `ComponentKind`, `ComponentGroupVersionKind` |
| 1 | `apis/core.oam.dev/v1alpha1/zz_generated.deepcopy.go` | Generated (`make manifests`) |
| 2 | `charts/vela-core/crds/core.oam.dev_components.yaml` | Generated CRD (controller-gen v0.22.0) |
| 2 | `apis/core.oam.dev/v1alpha1/component_crd_test.go`, `component_object_types_test.go` | CRD and JSON round-trip tests |
| 3 | `pkg/oam/labels.go` | `component.oam.dev/cluster`, `component.oam.dev/control-plane-for`, `component.oam.dev/dispatched-at`, `app.oam.dev/dispatch` |
| 3 | `apis/types/event.go` | `ReasonWaitingForTombstone` |
| 4 | `pkg/componentdispatch/payload.go` | Payload encode/decode, index entries and the index check |
| 4 | `pkg/componentdispatch/sign.go` | Spec signing and canonical JSON |
| 4 | `pkg/componentdispatch/seal.go` | Sealing sensitive observed values to the hub |
| 4 | `pkg/componentdispatch/status_sign.go` | vela-agent's status key and status signature |
| 4 | `pkg/componentdispatch/postrender.go` | Role constants, `PostRendered`/`Ready` conditions, PostDispatch rendering |
| 4 | `pkg/componentdispatch/resources.go` | `ExpandComponents`: an Application's resources read through its Components |
| 5 | `pkg/controller/core.oam.dev/v1beta1/application/component_dispatch.go` | Naming (`componentTarget`), labels, packaging, observations, `build` |
| 5 | `pkg/controller/core.oam.dev/v1beta1/application/component_dispatch_handler.go` | Delivery, revisions, tombstones, status trust (KEP-2.3) |
| 6 | `pkg/controller/core.oam.dev/v1alpha1/component/*.go` | vela-agent: conditions, health, observe (KEP-2.2) |
| 6 | `pkg/webhook/core.oam.dev/v1alpha1/component/validating_handler.go` | Producer-only admission |

The keys, trust push and dispatch credential (`keys.go`, `trustroot.go`, `pkg/multicluster/dispatch_credential.go`) belong to
KEP-2.5; the hub flow to KEP-2.3; the vela-agent reconciler to KEP-2.2.

## API

### Kind

```go
// Component is one component's rendered resources for one cluster, signed by the hub that
// rendered them. vela-agent in the target cluster verifies, applies, tracks and health-checks
// them, and reports back through status.
// +kubebuilder:object:root=true
// +kubebuilder:resource:categories={oam}
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="CLUSTER",type=string,JSONPath=`.spec.target.cluster`
// +kubebuilder:printcolumn:name="READY",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="REASON",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="REVISION",type=integer,JSONPath=`.spec.revision`
// +kubebuilder:printcolumn:name="OBSERVED",type=integer,JSONPath=`.status.observedRevision`
// +kubebuilder:printcolumn:name="AGE",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="MESSAGE",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].message`,priority=1
// +genclient
type Component struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec   ComponentSpec   `json:"spec"`
	Status ComponentStatus `json:"status,omitempty"`
}
```

CRD names: `components.core.oam.dev`, kind `Component`, list kind `ComponentList`, plural `components`, singular `component`,
category `oam`, scope `Namespaced`. **No short names.** `MESSAGE` shows only with `-o wide` (priority 1).

### Spec

Every spec field is covered by `spec.signature`. Who sets each: the hub (KEP-2.3), always.

```go
// +kubebuilder:validation:XValidation:rule="(has(self.delete) && self.delete) || has(self.payload)",message="payload is required unless delete is set"
type ComponentSpec struct {
	Target ComponentTarget `json:"target"`
	// +kubebuilder:validation:Minimum=1
	Revision int64 `json:"revision"`
	// +optional
	Delete bool `json:"delete,omitempty"`
	// +optional
	Resources []ComponentResource `json:"resources,omitempty"`
	// +optional
	Apply ComponentApply `json:"apply,omitempty"`
	// +optional
	Health ComponentHealth `json:"health,omitempty"`
	// +optional
	PostRender *ComponentPostRender `json:"postRender,omitempty"`
	// +optional
	Observe []ComponentObservation `json:"observe,omitempty"`
	// +optional
	Payload *ComponentPayload `json:"payload,omitempty"`
	// +optional
	Requester *ComponentRequester `json:"requester,omitempty"`
	Signature ComponentSignature `json:"signature"`
}
```

| Field | Type, validation | Meaning | When absent |
| --- | --- | --- | --- |
| `target.cluster` | string, `MinLength=1`, required | The cluster the Component is addressed to. vela-agent refuses any other (`WrongCluster`) | Refused by the API server |
| `revision` | int64, `Minimum=1`, required | Goes up by one each time the canonical spec changes. vela-agent refuses one lower than the last applied (`StaleRevision`) | Refused |
| `delete` | bool | A signed tombstone: vela-agent collects everything the Component tracks | An ordinary revision |
| `resources[]` | list of `ComponentResource` | Plain index of what the payload holds | Empty payload |
| `apply` | `ComponentApply` | Apply-time policies, in the shapes an Application declares them | No policies |
| `health` | `ComponentHealth` | Health CUE and its context, evaluated by vela-agent against live resources | No workload or trait health |
| `postRender` | `*ComponentPostRender` | PostDispatch traits vela-agent renders once the workload is healthy | `PostRendered=True, NoneDeclared` |
| `observe[]` | list of `ComponentObservation` | Live fields to report back | Nothing observed |
| `payload` | `*ComponentPayload` | Locates the rendered resources. Required unless `delete` (CEL) | Only on a tombstone |
| `requester` | `*ComponentRequester` | Identity vela-agent applies, state-keeps and collects as | vela-agent acts as itself |
| `signature` | `{keyID, value}`, both required strings | Hub's Ed25519 signature, base64 | `Unsigned` refusal (empty strings) |

```go
type ComponentTarget struct {
	// +kubebuilder:validation:MinLength=1
	Cluster string `json:"cluster"`
}

type ComponentRequester struct {
	// +kubebuilder:validation:MinLength=1
	User string `json:"user"`
	// +optional
	Groups []string `json:"groups,omitempty"`
}

type ComponentResource struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	// +optional
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	// Role is how health CUE refers to the resource: "output", or "outputs.<name>".
	// +optional
	Role string `json:"role,omitempty"`
	Definition ComponentResourceDefinition `json:"definition"`
	// SHA256 is the hash of the resource as it appears in the payload.
	SHA256 string `json:"sha256"`
}

type ComponentResourceDefinition struct {
	// +kubebuilder:validation:Enum=Component;Trait
	Kind string `json:"kind"`
	// Type is the ComponentDefinition or TraitDefinition name.
	Type string `json:"type"`
}

type ComponentApply struct {
	ApplyOnce      *ApplyOncePolicySpec      `json:"applyOnce,omitempty"`
	GarbageCollect *GarbageCollectPolicySpec `json:"garbageCollect,omitempty"`
	SharedResource *SharedResourcePolicySpec `json:"sharedResource,omitempty"`
	TakeOver       *TakeOverPolicySpec       `json:"takeOver,omitempty"`
	ReadOnly       *ReadOnlyPolicySpec       `json:"readOnly,omitempty"`
	ResourceUpdate *ResourceUpdatePolicySpec `json:"resourceUpdate,omitempty"`
	// AdoptFrom is the owner key (<kind>/<namespace>/<name>) whose resources this Component
	// takes over in place, as when it replaces the Application that applied them.
	AdoptFrom string `json:"adoptFrom,omitempty"`
}
```

The policy specs are the existing `v1alpha1` ones, unchanged: `applyOnce: {enable, rules[{selector, strategy}]}`,
`garbageCollect: {applicationRevisionLimit, keepLegacyResource, continueOnFailure, rules}`, and `sharedResource`, `takeOver`,
`readOnly`, `resourceUpdate` each as `{rules: [{selector, ...}]}`. They map straight onto `resourcekeeper.Policies` on
vela-agent.

```go
type ComponentHealth struct {
	// Context holds the render-time values health CUE reads as context.*.
	Context map[string]string `json:"context,omitempty"`
	// Workload is absent when the workload is not applied (a trait manages it).
	Workload *ComponentHealthSubject `json:"workload,omitempty"`
	Traits []ComponentTraitHealth `json:"traits,omitempty"`
}

type HealthSnippets struct {
	HealthPolicy string `json:"healthPolicy,omitempty"`
	CustomStatus string `json:"customStatus,omitempty"`
	Details      string `json:"details,omitempty"`
}

type ComponentHealthSubject struct {
	HealthSnippets `json:",inline"`
	// +kubebuilder:pruning:PreserveUnknownFields
	Parameter *runtime.RawExtension `json:"parameter,omitempty"`
	// Ancestors are the snippets of the definitions this one extends, nearest parent first.
	Ancestors []HealthSnippets `json:"ancestors,omitempty"`
}

type ComponentTraitHealth struct {
	Type                   string `json:"type"`
	ComponentHealthSubject `json:",inline"`
}
```

`health.context` is `definition.GetBaseContextLabels(wl.Ctx)` on the hub: `name`, `appName`, `appRevision` and the other base
labels as strings. The snippets are today's definition status CUE (`healthPolicy` setting `isHealth`, `customStatus` setting
`message`, `details`), read against `context.output` and `context.outputs.<name>`, which vela-agent fills from the resources
the index gives each role.

```go
type ComponentPostRender struct {
	// Context is what the templates read as context, without output and outputs.
	// +kubebuilder:pruning:PreserveUnknownFields
	Context *runtime.RawExtension `json:"context,omitempty"`
	// Namespace, when set, is where every rendered resource goes.
	Namespace string `json:"namespace,omitempty"`
	// +kubebuilder:validation:MinItems=1
	Traits []ComponentPostRenderTrait `json:"traits"`
}

type ComponentPostRenderTrait struct {
	// Type is the trait-type label its resources carry: the installed definition's name.
	Type string `json:"type"`
	// +kubebuilder:validation:MinItems=1
	Templates []ComponentTemplate `json:"templates"`
	// +kubebuilder:pruning:PreserveUnknownFields
	Parameter            *runtime.RawExtension `json:"parameter,omitempty"`
	Labels               map[string]string     `json:"labels,omitempty"`
	Annotations          map[string]string     `json:"annotations,omitempty"`
	FilterAnnotationKeys []string              `json:"filterAnnotationKeys,omitempty"`
}

type ComponentTemplate struct {
	Name     string `json:"name"`     // the definition's name, which render errors cite
	Template string `json:"template"`
}
```

`templates[0]` is the trait's own template, named as the Application names the trait; the rest are the definitions it
extends, nearest parent first.

```go
type ComponentObservation struct {
	// Resource is the role of a resource in spec.resources: "output", or "outputs.<name>".
	Resource string `json:"resource"`
	Name     string `json:"name"`
	// Path is a JSONPath into the live resource, e.g. ".status.readyReplicas".
	Path string `json:"path"`
	// Sensitive values are sealed to the hub's sealing key and reported in
	// status.sealedObserved, never in plain text.
	Sensitive bool `json:"sensitive,omitempty"`
}

type ComponentPayload struct {
	SecretRef ComponentSecretReference `json:"secretRef"` // {name}, in the Component's namespace
	Format    string                   `json:"format"`    // "gzip+json/v1"
	SHA256    string                   `json:"sha256"`    // hex sha256 of the Secret's data["payload"]
}

type ComponentSignature struct {
	KeyID string `json:"keyID"`
	Value string `json:"value"`
}
```

The hub writes observations with `name` set to the JSON list of the fields read, and `path` the same fields as a JSONPath
(see [Observations](#observations)). A read of a `Secret` is always `sensitive: true`.

### Status

Written by vela-agent only (KEP-2.2), through the status subresource.

```go
type ComponentStatus struct {
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	ObservedRevision   int64 `json:"observedRevision,omitempty"`
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	Health *common.ApplicationComponentStatus `json:"health,omitempty"`
	// +kubebuilder:pruning:PreserveUnknownFields
	Observed       map[string]runtime.RawExtension `json:"observed,omitempty"`
	SealedObserved map[string]map[string]string    `json:"sealedObserved,omitempty"`
	SealedWith     string                          `json:"sealedWith,omitempty"`
	Resources      []ComponentAppliedResource      `json:"resources,omitempty"`
	Signature      *ComponentSignature             `json:"signature,omitempty"`
}

type ComponentAppliedResource struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	Role       string `json:"role,omitempty"`
	Definition ComponentResourceDefinition `json:"definition"`
}
```

| Field | Meaning |
| --- | --- |
| `observedGeneration` | `metadata.generation` the conditions describe; set on every status write |
| `observedRevision` | Last revision verified and applied. On a tombstone, set to the tombstone's revision only once everything is collected |
| `conditions` | Stage conditions and the summary below |
| `health` | `common.ApplicationComponentStatus` (the shape of an Application's `status.services[]`); nil when health did not evaluate; cleared on a tombstone |
| `observed` | Role to a JSON object of observation name to value, for non-sensitive observations |
| `sealedObserved` | Role, then observation name, to the base64 NaCl anonymous box of the value's JSON |
| `sealedWith` | The `spec.signature.keyID` the sealed values are sealed to; empty when nothing is sealed |
| `resources` | What the current revision's ResourceTracker holds, payload and post-rendered alike, with role and definition from the index; sorted by kind, namespace, name; cleared on a tombstone |
| `signature` | vela-agent's Ed25519 signature over the rest of the status and the Component's UID; set on every status write: vela-core always wires vela-agent with a status key, created and published at start in its system namespace |

#### Who fills `health`

`status.health` is a `common.ApplicationComponentStatus`. vela-agent fills only the health fields, from
`componenthealth.Evaluate` (`pkg/componenthealth/componenthealth.go`) over `spec.health`:

| Field | vela-agent sets |
| --- | --- |
| `healthy` | `componenthealth.Rollup`: the workload's `isHealth` and no unhealthy trait. A `-cp` Component has no workload, so traits alone |
| `workloadHealthy` | The workload's `isHealth`; false on a `-cp` Component |
| `message` | The workload's `customStatus` message, else the first trait's that has one, else `traits are not healthy` on a `-cp` Component with an unhealthy trait |
| `details` | The workload's `details` |
| `traits[]` | `type`, `healthy`, `message`, `details` per `spec.health.traits[]` entry |
| `name`, `namespace`, `cluster`, `env`, `workloadDefinition`, others | Not set |

The hub never copies `status.health` into the Application whole. `reportComponentHealth`
(`pkg/controller/core.oam.dev/v1beta1/application/component_dispatch_handler.go`) builds the Application's
`status.services[]` entry itself:

| Field | Where it comes from |
| --- | --- |
| `name`, `workloadDefinition` | The hub's component |
| `namespace` | The component's namespace on the target cluster |
| `cluster` | The placement's cluster as the hub names it (empty for the hub) |
| `healthy` | Every Component of the component (main and `-cp`) healthy, and none with a vela-agent refusal on its `Ready` condition |
| `workloadHealthy`, `details` | The main Component's report only, never the `-cp` one's |
| `message` | A vela-agent refusal (`vela-agent on cluster <c>: <Reason>: <Message>`) when there is one, else the waiting or overdue message, else the first report's `message` |
| `traits` | Every Component's `traits[]`, joined |

The hub reads a report only when `status.observedRevision` equals `spec.revision` and the revision is not 0.
Until then it reports the component unhealthy with a waiting message; `workloadHealthy` keeps the main Component's
last report so PostDispatch traits a healthy workload was given stay rendered.

A field absent from `observed` means "not there yet": the resource could not be read, the path matched nothing, or a
sensitive value had no sealing key (`CannotSeal` event).

### CRD validation as generated

```yaml
            x-kubernetes-validations:
            - message: payload is required unless delete is set
              rule: (has(self.delete) && self.delete) || has(self.payload)
```

Other generated constraints: `spec.revision` `minimum: 1`; `target.cluster` and `requester.user` `minLength: 1`;
`postRender.traits` and `postRender.traits[].templates` `minItems: 1`; `definition.kind` `enum: [Component, Trait]`;
`health.*.parameter`, `postRender.context`, `postRender.traits[].parameter` and `status.observed` keep unknown fields;
`status.conditions` is a map list keyed by `type` with the standard `metav1.Condition` limits (message `maxLength: 32768`,
reason `maxLength: 1024`, type `maxLength: 316`).

## Where a Component lives

| Component | Cluster | Namespace | `spec.target.cluster` |
| --- | --- | --- | --- |
| Main Component for a placement | The placement's cluster | The component's namespace there: the topology policy's namespace override, else the Application's namespace (`util.NewApplicationResourceNamespaceAccessor(app.Namespace, overrideNamespace).Namespace()`) | The placement's cluster |
| Hub control-plane Component (only when the placement is not `local` and it carries something) | `local` (the hub) | The Application's namespace | `local` |

The payload Secret lives beside its Component: same cluster, same namespace. A placement on the hub itself (`local`) is
one Component, carrying its control-plane-only trait resources with the rest.

## Naming

```go
// pkg/controller/core.oam.dev/v1beta1/application/component_dispatch.go
const (
	payloadSuffix      = "-payload"
	controlPlaneSuffix = "-cp"
)

func (t componentTarget) name() string {
	parts := []string{t.app, t.component}
	if t.replicaKey != "" {
		parts = append(parts, t.replicaKey)
	}
	suffix := ""
	if t.controlPlaneFor == "" {
		parts = append(parts, t.cluster)
	} else {
		parts = append(parts, t.controlPlaneFor, t.controlPlaneNamespace)
		suffix = controlPlaneSuffix
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{t.appNamespace, t.app, t.component, t.replicaKey, t.cluster,
		t.controlPlaneFor, t.controlPlaneNamespace}, "/")))
	hash := "-" + hex.EncodeToString(sum[:4])
	readable := strings.Join(parts, "-")
	if limit := validation.LabelValueMaxLength - len(hash) - len(suffix); len(readable) > limit {
		readable = strings.TrimRight(readable[:limit], "-.")
	}
	return readable + hash + suffix
}

func (t componentTarget) controlPlane() componentTarget {
	cp := t
	cp.cluster = multicluster.ClusterLocalName // "local"
	cp.namespace = t.appNamespace
	cp.controlPlaneFor, cp.controlPlaneNamespace = t.cluster, t.namespace
	return cp
}
```

| Step | Rule |
| --- | --- |
| Readable part | `<app>-<component>[-<replicaKey>]-<cluster>`; for the control-plane Component `<app>-<component>[-<replicaKey>]-<placement cluster>-<placement namespace>` |
| Hash input | `appNamespace/app/component/replicaKey/cluster/controlPlaneFor/controlPlaneNamespace`, joined with `/`, empty parts kept. For the control-plane Component `cluster` is `local` |
| Hash | First 4 bytes of sha256, as 8 lower-case hex characters, after a `-` |
| Limit | 63 (`validation.LabelValueMaxLength`) minus 9 for the hash, minus 3 for `-cp`. The readable part is cut to that length, then trailing `-` and `.` are trimmed |
| Result | `readable-hash`, or `readable-hash-cp` |
| Payload Secret | `<Component name>-payload` (can reach 71 characters: Secret names allow 253) |

The placement's namespace is not in the main Component's hash: two placements in two namespaces of one cluster already
differ by namespace. It is in the control-plane hash, since every control-plane Component sits in the Application's
namespace.

Worked example (computed with the algorithm above), Application `shop` in `team-a`, component `backend`, cluster `prod-use1`,
no override:

| Object | Cluster/namespace | Name |
| --- | --- | --- |
| Component | `prod-use1` / `team-a` | `shop-backend-prod-use1-eb8daf62` |
| Payload Secret | `prod-use1` / `team-a` | `shop-backend-prod-use1-eb8daf62-payload` |
| Control-plane Component | `local` / `team-a` | `shop-backend-prod-use1-team-a-622eae69-cp` |

Tools and tests find a Component by its labels, never by rebuilding its name.

### Labels

Set on the Component and on its payload Secret (`componentTarget.labels()`):

| Label | Value |
| --- | --- |
| `app.oam.dev/name` | Application name |
| `app.oam.dev/namespace` | Application namespace |
| `app.oam.dev/component` | Component name |
| `component.oam.dev/cluster` | `target.cluster` (`local` on a control-plane Component) |
| `app.oam.dev/replicaKey` | Replica key, only when replicated |
| `component.oam.dev/control-plane-for` | The placement's cluster, only on a control-plane Component |

The hub refuses to adopt a live Component under the expected name whose labels differ:
`component <ns>/<name> on cluster <cluster> belongs to something else (<label>="<live>", not "<want>")`.

Annotation: `component.oam.dev/dispatched-at`, RFC 3339 UTC to the second, when the hub wrote the current revision. Kept
while the spec is unchanged. Not signed (metadata).

## Payload

| Property | Value |
| --- | --- |
| Secret type | `Opaque` |
| Name | `<Component name>-payload` |
| Namespace, cluster | The Component's |
| Data key | `payload` |
| Labels | The Component's labels (above) |
| Owner references | None. The Secret, like the Component, is recorded in the Application's ResourceTracker on the hub |
| Format | `gzip+json/v1`: gzip of the JSON array of the rendered objects, each exactly as rendered (explicit nulls kept) |
| Digest | Hex sha256 of the compressed bytes, in `spec.payload.sha256` |
| Size cap | 900KiB compressed (`MaxPayloadBytes = 900 * 1024`), under a Secret's 1MiB |
| Decode cap | 64MiB decompressed, so a small payload cannot expand without bound |
| Order of writes | Payload Secret, then Component, as separate dispatches |
| Overwritten | In place, per revision |

The hub removes `app.oam.dev/cluster` from each object before indexing and packing it: vela-agent applies a Component's
resources only where it is delivered, and the keeper would route by that label.

Refusal at dispatch, as the packaging error:

```
packaging component <Component name>: component payload is too large: <n>KiB compressed, over the 900KiB limit
```

`EncodePayload` (`pkg/componentdispatch/payload.go`) returns `ErrPayloadTooLarge` wrapped as
`component payload is too large: <n>KiB compressed, over the 900KiB limit`, with `<n>` the compressed size divided by
1024. `componentPackage.build` (`component_dispatch.go`) wraps it with `packaging component <name>: `.
The dispatch path (`generator.go`) wraps that with `DispatchComponent: `. So the step message reads, from an
`apply-component` step:

```
DispatchComponent: packaging component <Component name>: component payload is too large: <n>KiB compressed, over the 900KiB limit
```

From a `deploy` step, the health check and the dispatch both fail, and `pkg/workflow/providers/multicluster/deploy.go`
joins them:

```
Found 2 errors. [(error health check from <cluster>/<ns>/<replica>/<component>: packaging component <Component name>: component payload is too large: ...), (error encountered in cluster <cluster>: DispatchComponent: packaging component <Component name>: component payload is too large: ...)]
```

[KEP-2.3's implementation](../2.3-hub-controller/implementation.md) traces each path.

vela-agent's checks on read, each a `Verified=False` refusal:

| Check | Reason | Message |
| --- | --- | --- |
| `spec.payload` absent | `PayloadMissing` | `component has no payload` |
| Secret not readable | `PayloadMissing` | `reading payload secret <name>: <err>` |
| Format not `gzip+json/v1` | `PayloadMismatch` | `payload format "<f>" is not "gzip+json/v1"` |
| Digest differs | `PayloadMismatch` | `component payload does not match its digest: sha256 <got>, signed <want>` |
| Index differs | `PayloadMismatch` | `component payload does not match its resource index: <problems joined by "; ", sorted>` where each problem is `<Kind> <ns>/<name> is not in the index`, `... differs from its indexed hash` or `... is indexed but not in the payload` |
| A resource names a cluster | `PayloadMismatch` | `<Kind> <ns>/<name> names cluster "<c>": a Component's resources apply only where it is delivered` |
| Decompression | `PayloadMismatch` | `decompressing payload: <err>` or `decompressing payload: over 64MiB` |

## Resource index

One `spec.resources` entry per object in the payload.

| Field | Source |
| --- | --- |
| `apiVersion`, `kind`, `namespace`, `name` | The object |
| `role` | `output` for the workload; `outputs.<name>` for an object carrying `trait.oam.dev/resource: <name>`; empty otherwise |
| `definition` | `{kind: Component, type: <component type>}` for the workload and auxiliary outputs (`trait.oam.dev/type: AuxiliaryWorkload`); `{kind: Trait, type: <trait name as the Application names it>}` for a trait's, falling back to the `trait.oam.dev/type` label |
| `sha256` | Hex sha256 of the object's canonical JSON (below), after the cluster label is dropped |

Role grammar: `output` | `outputs.` + the `trait.oam.dev/resource` value. A component's own outputs and a trait's can share a
role; where one is needed (health of the workload, observations), the component's own wins over a trait's.

`ComponentResourceDefinition.Trait()` returns the type for `Kind == Trait`, empty otherwise: that is what tools put in a
`ManagedResource`'s `trait`.

## Signing

```go
// pkg/componentdispatch/sign.go
const messagePrefix = "core.oam.dev/v1alpha1 Component\n"

func signingMessage(c *v1alpha1.Component) ([]byte, error) {
	spec := c.Spec.DeepCopy()
	spec.Signature = v1alpha1.ComponentSignature{}
	body, err := canonicalJSON(struct {
		Namespace string                  `json:"namespace"`
		Name      string                  `json:"name"`
		Spec      *v1alpha1.ComponentSpec `json:"spec"`
	}{c.Namespace, c.Name, spec})
	...
	return append([]byte(messagePrefix), body...), nil
}

// canonicalJSON: marshal, decode with apimachinery's JSON (whole numbers as int64), drop
// null-valued object fields (list elements kept), marshal again (sorted keys, no whitespace).
func canonicalJSON(v interface{}) ([]byte, error) {
	data, err := json.Marshal(v)
	...
	var generic interface{}
	if err := utiljson.Unmarshal(data, &generic); err != nil { ... }
	return json.Marshal(dropNulls(generic))
}
```

The signature is Ed25519 over that message, `value` base64 (standard). It covers namespace, name and every spec field:
`target`, `revision`, `delete`, `resources`, `apply`, `health`, `postRender`, `observe`, `payload`, `requester`. Metadata
(labels, annotations, finalizers) is not covered.

vela-agent's verify errors (reason in brackets):

| Error | Reason |
| --- | --- |
| `component is not signed` | `Unsigned` |
| `component is signed by an untrusted key: "<id>"`, with ` (this cluster trusts no hub keys yet)` when it trusts none | `UntrustedKey` |
| `component signature does not verify: signature is not base64` / `component signature does not verify under key "<id>"` | `BadSignature` |
| `component is addressed to cluster "<target>", this is "<cluster>"` | `WrongCluster` |
| `revision <n> is older than revision <m>, already applied` | `StaleRevision` |

`SameSpec(a, b)` compares canonical specs without signatures. The hub uses it to decide the revision: none live is 1, a
live one with the same spec keeps its revision (re-signing with a new key does not bump it), anything else is live + 1.

### Status signature

```go
// pkg/componentdispatch/status_sign.go
const statusSignDomain = "vela-component-status/v1\n"

func statusMessage(comp *v1alpha1.Component) ([]byte, error) {
	status := comp.Status.DeepCopy()
	status.Signature = nil
	raw, _ := json.Marshal(status)
	var v interface{}
	_ = utiljson.Unmarshal(raw, &v) // int64 where it fits, float64 otherwise
	canonical, _ := json.Marshal(v)
	return append([]byte(statusSignDomain+string(comp.UID)+"\n"), canonical...), nil
}
```

Unlike the spec message, nulls are not dropped. The key lives in Secret `vela-agent-status-key` (data `key.seed`, `key.id`,
the ID `agent-<6 hex>`) in vela-agent's system namespace; the public half in ConfigMap `vela-agent-status-key` (data `key.id`,
`key.pub` base64). A `--dispatch-only` join records it on the hub as `<id>:<base64 key>` (KEP-2.5). The hub's checks:
`the status is not signed`, `the status is signed with key "<x>", not the cluster's "<y>"`, `the status signature is not base64`,
`the status signature does not verify`.

### Sealing

A sensitive observed value is sealed with `box.SealAnonymous` (NaCl, X25519) to the sealing key of
`spec.signature.keyID`, base64. The hub derives that X25519 key from the signing key's seed with
`hkdf.Key(sha256.New, seed, nil, "kubevela component outputs v1", 32)`, and publishes the public half in the trust
Secret as `<keyID>.seal` (32 raw bytes). Details are KEP-2.5.

## Observations

The hub adds one observation per distinct read another component makes of a resource this Component carries:

```go
// observedRead: the role a read names, and the fields to observe: up to the first list
// index, or a field JSONPath cannot spell, whose parent is observed whole.
for i, f := range fields {
	if f == "" || strings.ContainsAny(f, "[]{}\\ ") || isIndex(f) {
		return role, fields[:i], true
	}
}

func observationName(fields []string) string { b, _ := json.Marshal(fields); return string(b) } // ["status","readyReplicas"]
func observationPath(fields []string) string  { /* ".status.readyReplicas", dots in a field escaped as \. */ }
```

So a read of `$(component.db.outputs.creds.data.password)` becomes
`{resource: outputs.creds, name: '["data","password"]', path: .data.password, sensitive: true}` when `creds` is a Secret.
An empty `path` observes the whole object (vela-agent drops `metadata.managedFields`). Observations are sorted by resource,
then name. vela-agent evaluates `path` with client-go `jsonpath` (`AllowMissingKeys`), wrapped as `{<path>}`, taking the first
result. The hub rebuilds each role's object from the names, parents before children.

## Conditions

Six stage conditions, in order, then four summary conditions. Every status write sets all of them for the current
generation.

| Condition | True reason | Other reasons (status) |
| --- | --- | --- |
| `Verified` | `Verified` | `Unsigned`, `UntrustedKey`, `BadSignature`, `WrongCluster`, `StaleRevision`, `PayloadMismatch`, `PayloadMissing` (False) |
| `Applied` | `Applied` | `ApplyFailed`, `ApplyRejected` (Invalid, Forbidden or BadRequest from the API server), `StaleTracker`, `Deleting`, `Deleted` (False) |
| `WorkloadHealthy` | `WorkloadHealthy` | `WorkloadUnhealthy` (False), `EvaluationFailed` (Unknown) |
| `PostRendered` | `PostRendered`, or `NoneDeclared` with no `spec.postRender` | `WaitingForWorkload`, `NoWorkload`, `RenderFailed`, `ApplyFailed`, `ApplyRejected` (False) |
| `TraitsHealthy` | `TraitsHealthy`, or `NoneDeclared` with no traits | `TraitUnhealthy` (False), message `<type>: <message>` joined by `; ` |
| `Collected` | `Collected` | `Collecting` (False), message `collecting what earlier revisions applied` |
| `Healthy` | `Healthy` (message: `status.health.message`) | the failing one of WorkloadHealthy or TraitsHealthy's reason; `NotReached` (Unknown) |
| `Ready` | `Ready` | reason and message of the first stage not True |
| `Reconciling` | True when not ready and not stalled, except a collected tombstone (`Deleted`) | False with reason `Ready` when ready |
| `Stalled` | True when the first stage not True has a stalled reason | False with reason `Ready` when ready |

Every stage after the first that has not passed is `Unknown`, `NotReached`, so nothing from an earlier revision reads True.
Stalled reasons: `Unsigned`, `UntrustedKey`, `BadSignature`, `WrongCluster`, `StaleRevision`, `StaleTracker`, `ApplyRejected`,
`EvaluationFailed`, `RenderFailed`, `NoWorkload`.

Fixed messages: `waiting for the workload to be healthy`; `PostDispatch traits render against the workload, and this
Component applies none`; `tombstone: resources collected`; `tombstone: collecting resources`; `tombstone: <err>`;
`ResourceTracker <rt> belongs to an earlier Component <name> (uid <uid>): delete it to let this one apply`.

```mermaid
flowchart LR
  V[Verified] -->|True| A[Applied]
  A -->|True| W[WorkloadHealthy]
  W -->|True| P[PostRendered]
  P -->|True| T[TraitsHealthy]
  T -->|True| C[Collected]
  C -->|True| R[Ready=True]
  V & A & W & P & T & C -->|first not True| N["later stages Unknown/NotReached; Ready=False with its reason"]
```

The hub reads `Ready` only when its `observedGeneration` equals the Component's generation, and `status.health` only when
`observedRevision == spec.revision`.

## Settings

| Kind | Name | Value or meaning |
| --- | --- | --- |
| Feature gate | `EnableComponentDispatch` | Alpha, default off. Hub dispatch, vela-agent, the Component webhook |
| Annotation on an Application | `app.oam.dev/dispatch: component` | Opt the Application in (with the gate) |
| Finalizer | `component.oam.dev/resource-tracker` | vela-agent's, holds a Component until its resources are collected or deliberately left |
| Webhook | `validating.core.oam-dev.v1alpha1.components`, path `/validating-core-oam-dev-v1alpha1-components` | CREATE and UPDATE on `components`, failure policy `Fail`, rendered only with `featureGates.enableComponentDispatch` |
| Flag | `--component-producers` | Usernames and `group:<name>` allowed to create a Component or change its spec |
| Chart | `agent.producers` | Producers besides vela-core's own service account |
| Event (hub, on the Application) | `WaitingForTombstone`, `UnverifiedComponentStatus` | |
| Event (vela-agent, on the Component) | every refusal reason, `StaleTracker`, `PostRender<reason>`, `CannotSeal` | |

Webhook messages:

```
"<user>" may not create a Component: only its producers may (<sorted producers, comma-separated>)
"<user>" may not change the spec of a Component: only its producers may (...)
"<user>" may not create a Component: no producers are configured (--component-producers)
component producer "group:" names no group
```

Metadata-only updates and deletes are admitted from anyone RBAC allows (deletes are not sent to the webhook at all).

Flags and values for vela-agent and the hub (`--agent-only`, `--agent-cluster-name`, intervals, signing key age) are in
KEP-2.2, 2.3 and 2.5.

## Rules that are easy to get wrong

| Rule | Why the obvious approach fails |
| --- | --- |
| Sign canonical JSON as the API server returns it, nulls dropped, whole numbers as int64 | Raw fields such as `health.parameter` come back rewritten; signing the bytes as written fails verification after one round trip |
| The signature covers namespace and name as well as the spec | A Component copied to another name or namespace must not verify |
| The payload keeps objects exactly as rendered; only hashes use canonical JSON | An explicit null can matter to the apply |
| The CEL rule is `(has(self.delete) && self.delete) || has(self.payload)` | Bare `self.delete` happens to pass because `||` absorbs the missing-field error, which is fragile |
| Every name ends in the hash, however short | Dash-joined parts are ambiguous (`web` with replica `eu` against `web-eu`); the second placement was refused for good |
| Names fit 63 characters | vela-agent labels everything it applies with the Component's name, and a label value caps at 63; a long name never applied |
| The control-plane name carries the placement's namespace, and its hash covers it | Every control-plane Component sits in the Application's namespace; two namespaces of one cluster shared one and overwrote each other |
| Strip `app.oam.dev/cluster` before indexing; vela-agent refuses any payload or post-rendered object still naming a cluster | The keeper routes by that label, so a resource would go somewhere other than where the Component is delivered |
| Write the payload, then the Component; vela-agent rechecks a missing or mismatched payload after the health recheck, not the 5m resync | Each write can land first; the hub rewrites both until they agree |
| vela-agent reads the payload from the API server, not the cache | The cache watches every Secret in the cluster, and could serve the previous revision's payload for a new Component |
| A revision only moves when the canonical spec changes | Revision as Application generation bumps with nothing to do, and vela-agent re-applies |
| Test `observedRevision == revision` before reading health, and Ready's `observedGeneration` | An older revision's health reads as the new one's |
| Find a Component by labels; refuse one whose labels name another Application, component or cluster | The name is a hash and could, in theory, collide; tools cannot rebuild it from labels (the control-plane namespace is hashed, not labelled) |
| `status.resources` is the list tools show, not the spoke's ResourceTrackers | The hub cannot reach those once spokes pull |
| A status from a `--dispatch-only` cluster that does not verify is emptied, so it reads as not yet applied | The hub reads it through cluster-gateway, which could forge health and observed values feeding other renders |

## Interfaces

| Seam | Caller to callee | Through | Rule |
| --- | --- | --- | --- |
| 2.3 hub to 2.1 | Hub writes | Component and payload Secret on the target cluster | Payload first; signed spec; revision rule above; labels must match |
| 2.1 to 2.2 vela-agent | vela-agent reads | Component, payload Secret (API server read) | Verify, then target, then revision, then payload digest and index, before any apply |
| 2.2 to 2.3 | Hub reads | `status` | Health only for the current revision; `Ready` only for the current generation; status signature checked for `--dispatch-only` clusters |
| 2.5 keys | Hub signs, vela-agent verifies and seals | `spec.signature.keyID`, trust Secret `vela-component-trust`, `<keyID>.seal` entries | `sealedWith` is the key that signed the spec observed |
| 2.4 dispatchers | Dispatcher delivers | The Component and payload pair | May wrap, never alter: any change breaks the signature or digest |
| Tools (`vela status --tree`, VelaQL, VelaUX) | Read | `componentdispatch.ExpandComponents` | Replace each tracked Component with its `status.resources`; hide its payload Secret; a Component that cannot be read is listed as itself; one gone lists nothing |
| `--dispatch-only` admission | Spoke admission policy | ValidatingAdmissionPolicy `vela-dispatch` (`admissionregistration.k8s.io/v1`) | The hub's credential writes no Component in `vela-system`. In `vela-system` the only Secret it writes is the trust Secret `vela-component-trust`. Elsewhere it writes only Opaque Secrets named `*-payload` with a `component.oam.dev/cluster` label, checked on the object before and after an update. See [KEP-2.5](../2.5-credential-model/implementation.md) |

### Go clients

No typed clientset, listers or informers are generated for `v1alpha1` (no `client-gen`, `lister-gen` or `informer-gen`
target exists in the repo). Every reader uses the controller-runtime client with the scheme `register.go` adds
`Component`/`ComponentList` to, and vela-agent watches through a controller-runtime controller.

### Listing through Components

```go
// pkg/componentdispatch/resources.go
func ExpandComponents(ctx context.Context, cli client.Reader, mrs []v1beta1.ManagedResource) []v1beta1.ManagedResource
```

It returns a new slice, in the order of `mrs`. Each record is handled as follows:

| Record | Result |
| --- | --- |
| A Component (`core.oam.dev/v1alpha1`, kind `Component`) read in its cluster (`multicluster.WithCluster`, empty cluster read as `local`) | One `ManagedResource` per `status.resources` entry, in status order |
| A Component that is not found | Nothing |
| A Component that cannot be read for another reason | The record itself, unchanged |
| A `v1` Secret named by a read Component's `spec.payload.secretRef`, in that cluster and namespace | Dropped |
| Anything else | Unchanged |

A record made from `status.resources` fills only these fields:

| `ManagedResource` field | Value |
| --- | --- |
| `Cluster` | The Component record's cluster |
| `APIVersion`, `Kind`, `Namespace`, `Name` | The `status.resources` entry |
| `Component` | The Component record's `component` |
| `Trait` | `definition.Trait()`: the trait type for `kind: Trait`, else empty |

`Data` (`raw`), `Deleted`, `SkipGC` and the other `ObjectReference` fields (`uid`, `resourceVersion`, `fieldPath`) are left zero. Callers: `vela status --tree` (`references/cli/status.go`)
and the VelaQL collectors (`pkg/workflow/providers/query/collector.go`, `pkg/workflow/providers/legacy/query/collector.go`),
which VelaUX reads through.

## Tests

| File | Covers |
| --- | --- |
| `apis/core.oam.dev/v1alpha1/component_crd_test.go` | envtest against the CRD: payload admitted, missing payload refused with the CEL message, tombstone needs none, revision starts at 1, target required, health parameters and observations keep their fields. Needs `KUBEBUILDER_ASSETS` |
| `apis/core.oam.dev/v1alpha1/component_object_types_test.go` | Kind registered, JSON round trip, JSON field names |
| `pkg/componentdispatch/payload_test.go` | Round trip, digest mismatch refused, oversized refused, index must match, index entry leaves role blank, explicit nulls kept |
| `pkg/componentdispatch/sign_test.go` | Verifies, survives the API server round trip, tampering fails, errors name what failed, either key verifies during rotation |
| `pkg/componentdispatch/status_sign_test.go` | A status vela-agent signed verifies, anyone else's does not |
| `pkg/componentdispatch/seal_test.go` | Sealed values open only with the ring, derived keys separate, trust Secret carries sealing keys |
| `pkg/componentdispatch/resources_test.go` | Tools list applied resources, gone Component lists nothing, unreadable one listed as itself |
| `pkg/controller/core.oam.dev/v1beta1/application/component_dispatch_test.go` | `TestComponentNames`, `TestControlPlaneNamesAreOnePerPlacement`, `TestComponentNamesAreValidAndOnePerPlacement` (63 characters, DNS-1123, dash ambiguity, two namespaces), packaging and observations |
| `pkg/controller/core.oam.dev/v1alpha1/component/status_test.go` | Stage conditions and the kstatus summary (checked with `sigs.k8s.io/cli-utils` `status.Compute`) |
| `pkg/webhook/core.oam.dev/v1alpha1/component/validating_handler_test.go` | Producers write, others refused on spec, others delete, metadata-only allowed, no producers refuses all, parsing |

e2e: `test/e2e-multicluster-test/multicluster_component_dispatch_test.go`, label `component-dispatch`, run by
`make e2e-component-dispatch-test` after `make e2e-setup-component-dispatch` (hub with `EnableComponentDispatch` and the CEL
expressions gate, worker with `agent.only`), and in CI as job `e2e-component-dispatch-tests` in `.github/workflows/e2e-test.yml`.
The API-relevant specs: each placement delivered as a Component found by labels, vela-agent rendering PostDispatch traits,
collection on delete; a control-plane-only trait's resources on the hub in a `-cp` Component.

To see the API on a running pair:

```bash
kubectl --context hub get components.core.oam.dev -A -o wide
kubectl --context worker get components.core.oam.dev -n team-a -l app.oam.dev/name=shop -o yaml
kubectl --context worker get secret -n team-a -l app.oam.dev/name=shop,component.oam.dev/cluster=prod-use1 \
  -o jsonpath='{.items[0].data.payload}' | base64 -d | gunzip | jq '.[].kind'
```

## Decisions

| Chosen | Rejected | Why |
| --- | --- | --- |
| `core.oam.dev/v1alpha1`, kind `Component` | `v2alpha1` | A new kind, and `v2alpha1` implies a v2 API that does not exist |
| One Component per component per cluster | One per component for all clusters | Each cluster verifies and reports on its own |
| Payload in a Secret named by the spec, sha256 signed | Inline in the spec; encrypted payload now | Rendered Secret data would sit in a non-Secret object; etcd's object cap |
| One payload Secret per Component, overwritten per revision | One per revision | Fewer objects; digest pins the revision |
| No chunking; refuse over 900KiB | Splitting across Secrets | No real component has hit it |
| Health in plain `spec.health`, signed | Inside the payload | vela-agent and tools read it without decoding |
| `spec.apply` reuses the existing policy specs | New shapes | Maps straight onto `resourcekeeper.Policies` |
| Component and payload in the component's namespace on the target cluster | App namespace (may not exist there); `vela-system` (names would need the namespace folded in) | |
| Every name ends with a hash over all parts | Hash only past 63 characters; generated names | Dash ambiguity and readability |
| Revision moves only on a spec change | Application generation | Avoids re-applies with nothing to do |
| `definition: {kind, type}` per resource | A `trait` field, empty for the component's own | Readers no longer infer from a missing field |
| Observation names as JSON field lists | Free names | The hub puts the value back where it was read from |
| Producers only may write a spec; anyone RBAC allows may delete | Producers for deletes too | Namespace and garbage collectors are not producers, so namespaces stayed Terminating |
| `spec.requester` carried and signed | Hub writes as vela-core after its own checks | The target cluster's RBAC bounds what the Application may do |

Open:

- Whether users may create Components directly, and in what shape.
- Payload encryption for OCM and pull.
- PostDispatch outputs that vela-agent renders are not held to the hub's admission checks.

## Differences from the design

None: the README matches the code as built.
