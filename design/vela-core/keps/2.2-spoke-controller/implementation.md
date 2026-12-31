# KEP-2.2 vela-agent: implementation

The build reference beside [README.md](README.md). The README is the design; this file is what the prototype does,
taken from the code on `feat/component-dispatch` (`969a09a61`, on upstream master `d3e52d8f1`) and its tests. Where the
two differ, see [Differences from the design](#12-differences-from-the-design).

Component dispatch is a concept with a working prototype. Nothing here is a release plan.

---

## 1. Status

| Part | State | Notes |
| --- | --- | --- |
| Component reconciler (verify, payload, apply, track, GC, health, status) | Built | `pkg/controller/core.oam.dev/v1alpha1/component` |
| Signed tombstones, bare-delete handling, finalizer | Built | |
| Replay refusal against status and trackers | Built | |
| `spec.requester` impersonation | Built | apply, state-keep and collection, PostDispatch outputs included |
| `spec.apply.adoptFrom` (handover) | Built | apply library `AdoptFrom` |
| PostDispatch rendering on the agent | Built | CUE standard library only |
| `spec.observe` with sealing | Built | NaCl anonymous box to the signing key's sealing key |
| Stage conditions plus `Ready` / `Reconciling` / `Stalled` | Built | kstatus-readable, checked with `sigs.k8s.io/cli-utils` in tests |
| Not-ready recheck backoff (1s doubling to 10s) | Built | |
| Trust Secret watch, re-checking unverified Components | Built | single-object cache |
| Trust root pinning and the accepted trust list | Built | only when a root is pinned (dispatch-only join) |
| Status signing (`status.signature`) | Built | unconditional on every agent |
| Component admission webhook (producers only) | Built | |
| vela-core as vela-agent (`--agent-only`, chart `agent.only`) | Built | |
| vela-agent as its own binary, image and chart | Proposed | README phase 2 |
| Pull delivery (OCM, agent pull) | Proposed | README phase 3 |
| Component-level lifecycle workflows | Proposed | no engine in vela-agent |
| KEP-2.15 Operation steps for a dispatched cluster | Not part of this KEP | KEP-2.15 runs them on the hub through cluster-gateway; nothing on the dispatched cluster runs them (see section 8) |
| Configurable resync and health-recheck intervals | Partly built | fields on `Reconciler`, no flag sets them |

---

## 2. Files

`git diff --stat upstream/master feat/component-dispatch` lists the whole feature. The rows below are vela-agent's part,
in build order. Hub dispatch (KEP-2.3) and the key push (KEP-2.5) are named only where vela-agent depends on them.

| Order | File | What it is for |
| --- | --- | --- |
| 1 | `apis/core.oam.dev/v1alpha1/component_object_types.go`, `register.go`, `zz_generated.deepcopy.go`, `charts/vela-core/crds/core.oam.dev_components.yaml` | The `Component` API (KEP-2.1). Everything below reads it |
| 2 | `pkg/resourcetracker/tracked.go` | `OtherOwnerError`, a typed error for a tracker of an earlier owner of the same name |
| 3 | `pkg/utils/apply/apply.go` | `AdoptFrom(keys...)` apply option: the ownership check accepts objects controlled by exactly those owners |
| 4 | `pkg/resourcekeeper/owner.go`, `keeper_options.go`, `dispatch.go`, `statekeep.go`, `gc.go`, `delete.go`, `containsresources.go`, `resourcekeeper.go` | `Policies.AdoptFrom`; `Options.Requester`/`OwnObject`/`OwnRecord`/`BeforeDelete`; `asOwnerOf`/`asReaderOf` replacing a blanket `asRequester` |
| 5 | `pkg/componentdispatch/sign.go` | `TrustedKeys.Verify`, the signing message, canonical JSON |
| 6 | `pkg/componentdispatch/payload.go` | `DecodePayload`, `IndexEntry`, `CheckIndex`, format and key constants |
| 7 | `pkg/componentdispatch/keys.go`, `seal.go`, `trustroot.go` | Trust Secret parsing, sealing keys, pinned root, trust-list verification |
| 8 | `pkg/componentdispatch/status_sign.go` | vela-agent's status key and `SignStatus` |
| 9 | `pkg/oam/util/trait_output.go`, `pkg/cue/definition/template.go`, `pkg/appfile/appfile.go` | Trait-output finishing moved out of `pkg/appfile` so the hub and vela-agent share it (`NameTraitOutput`, `InheritAnnotations`, `SetDefaultNamespace`, `TraitOutput`, `TraitOutputs`); see 4.7. `NewTraitAbstractEngineWithTypeLabel` is used as it is on master |
| 10 | `pkg/componentdispatch/postrender.go` | `PostRender`, `CheckPostRenderable`, roles, the shared condition and reason names |
| 11 | `pkg/controller/core.oam.dev/v1alpha1/component/component_controller.go` | The reconciler: constants, verify, apply, tombstone, finalize, requeue, watches |
| 12 | `.../component/status.go` | Stage summary, `Ready`/`Reconciling`/`Stalled`, status signing, apply failure reasons |
| 13 | `.../component/health.go` | Health evaluation and `spec.observe` |
| 14 | `.../component/postrender.go` | PostDispatch on the agent |
| 15 | `.../component/trust.go` | `SecretKeySource` (what this cluster trusts). `TrustPusher` in the same file is the hub's (KEP-2.5) |
| 16 | `pkg/webhook/core.oam.dev/v1alpha1/component/validating_handler.go` | Producer-only admission |
| 17 | `pkg/features/controller_features.go` | `EnableComponentDispatch` gate |
| 18 | `pkg/utils/requiredcrds/required_crds.go` | `requiredcrds.Agent`, `VerifyCRDs` |
| 19 | `cmd/core/app/config/agent.go`, `options/options.go` | Agent flags |
| 20 | `cmd/core/app/server.go` | `prepareManager` (agent-only start), `newCache`, no external CUE packages under `--agent-only` |
| 21 | `cmd/core/app/component_dispatch.go` | `setupAgent` (reconciler, webhook, status key) and `setupComponentDispatch` (hub: agent plus trust push) |
| 22 | `charts/vela-core/values.yaml`, `templates/kubevela-controller.yaml`, `templates/_helpers.tpl`, `templates/admission-webhooks/validatingWebhookConfiguration.yaml`, `templates/NOTES.txt`, other templates guarded by `agent.only`, `README.md` | Chart: gate, `agent.*` values, the Component webhook entry |
| 23 | `hack/debug-webhook-setup.sh`, `pkg/webhook/core.oam.dev/register_paths_test.go` | The webhook path in the third place it is written |
| 24 | Tests (section 9), `makefiles/e2e.mk`, `.github/workflows/e2e-test.yml` | |

`pkg/componenthealth` (health evaluation shared with the Application controller) already exists upstream and is used
unchanged.

---

## 3. API and types

The full `Component` type is KEP-2.1's. What vela-agent reads and writes, as written in
`apis/core.oam.dev/v1alpha1/component_object_types.go` (comments trimmed):

```go
// +kubebuilder:printcolumn:name="CLUSTER",type=string,JSONPath=`.spec.target.cluster`
// +kubebuilder:printcolumn:name="READY",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="REASON",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="REVISION",type=integer,JSONPath=`.spec.revision`
// +kubebuilder:printcolumn:name="OBSERVED",type=integer,JSONPath=`.status.observedRevision`
// +kubebuilder:printcolumn:name="AGE",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="MESSAGE",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].message`,priority=1
type Component struct { ... Spec ComponentSpec `json:"spec"`; Status ComponentStatus `json:"status,omitempty"` }

// +kubebuilder:validation:XValidation:rule="(has(self.delete) && self.delete) || has(self.payload)",message="payload is required unless delete is set"
type ComponentSpec struct {
	Target     ComponentTarget        `json:"target"`               // Cluster: MinLength=1
	Revision   int64                  `json:"revision"`             // Minimum=1
	Delete     bool                   `json:"delete,omitempty"`
	Resources  []ComponentResource    `json:"resources,omitempty"`
	Apply      ComponentApply         `json:"apply,omitempty"`
	Health     ComponentHealth        `json:"health,omitempty"`
	PostRender *ComponentPostRender   `json:"postRender,omitempty"`
	Observe    []ComponentObservation `json:"observe,omitempty"`
	Payload    *ComponentPayload      `json:"payload,omitempty"`
	Requester  *ComponentRequester    `json:"requester,omitempty"`  // User: MinLength=1; Groups optional
	Signature  ComponentSignature     `json:"signature"`            // KeyID, Value
}

type ComponentResource struct {
	APIVersion, Kind string; Namespace string `json:"namespace,omitempty"`; Name string
	Role       string                      `json:"role,omitempty"` // "output" or "outputs.<name>"
	Definition ComponentResourceDefinition `json:"definition"`     // Kind: Enum=Component;Trait, Type
	SHA256     string                      `json:"sha256"`
}

type ComponentApply struct {
	ApplyOnce *ApplyOncePolicySpec; GarbageCollect *GarbageCollectPolicySpec; SharedResource *SharedResourcePolicySpec
	TakeOver *TakeOverPolicySpec; ReadOnly *ReadOnlyPolicySpec; ResourceUpdate *ResourceUpdatePolicySpec
	AdoptFrom string `json:"adoptFrom,omitempty"` // owner key <kind>/<namespace>/<name>
}

type ComponentObservation struct {
	Resource  string `json:"resource"` // a role in spec.resources
	Name      string `json:"name"`
	Path      string `json:"path"`     // JSONPath; empty is the whole resource less managedFields
	Sensitive bool   `json:"sensitive,omitempty"`
}

type ComponentPayload struct {
	SecretRef ComponentSecretReference `json:"secretRef"` // Name, in the Component's namespace
	Format    string                   `json:"format"`    // "gzip+json/v1"
	SHA256    string                   `json:"sha256"`
}

type ComponentStatus struct {
	ObservedGeneration int64                                 `json:"observedGeneration,omitempty"`
	ObservedRevision   int64                                 `json:"observedRevision,omitempty"`
	Conditions         []metav1.Condition                    `json:"conditions,omitempty"` // listType=map, listMapKey=type
	Health             *common.ApplicationComponentStatus    `json:"health,omitempty"`
	Observed           map[string]runtime.RawExtension       `json:"observed,omitempty"`       // role -> {name: value}
	SealedObserved     map[string]map[string]string          `json:"sealedObserved,omitempty"` // role -> name -> sealed
	SealedWith         string                                `json:"sealedWith,omitempty"`
	Resources          []ComponentAppliedResource            `json:"resources,omitempty"`
	Signature          *ComponentSignature                   `json:"signature,omitempty"`
}
```

`ComponentHealth` (`context`, `workload`, `traits[]` with `type`), `ComponentHealthSubject` (`healthPolicy`, `customStatus`,
`details`, `parameter`, `ancestors[]`) and `ComponentPostRender` (`context`, `namespace`, `traits[]` with `type`,
`templates[]` MinItems=1, `parameter`, `labels`, `annotations`, `filterAnnotationKeys`; `traits` MinItems=1) are as in
KEP-2.1.

Who writes what:

| Field | Written by | vela-agent's use |
| --- | --- | --- |
| `metadata.finalizers` | vela-agent | adds `component.oam.dev/resource-tracker` after verification, removes it on release |
| `spec.*` | the hub (a producer) | read only; every field is covered by `spec.signature` |
| `status.*` | vela-agent | written by `Status().Update` on every reconcile that gets past loading the trackers |

### Shared-library changes not on master

These are the changes to the apply, ResourceTracker and ResourceKeeper libraries that vela-agent and the hub need.
`Options.Requester` and `asRequester` are already on master; everything below is new.

#### `resourcetracker.OtherOwnerError`

`pkg/resourcetracker/tracked.go`:

```go
// OtherOwnerError is a tracker under an owner's name that belongs to an earlier owner of that
// name, one with another UID.
type OtherOwnerError struct {
	Tracker, Kind, Key, UID string
}

func (e *OtherOwnerError) Error() string {
	return fmt.Sprintf("resourcetracker %s exists but is controlled by another %s %s (uid: %s)", e.Tracker, e.Kind, e.Key, e.UID)
}
```

`(*Base).LoadTrackers` returns it, in place of master's plain `errors.Errorf` with the same text, when a tracker found by
the owner's `owner.oam.dev/kind|name|namespace` labels carries a non-empty `owner.oam.dev/uid` other than the owner's.
`Tracker` is the tracker's name, `Kind` the owner kind, `Key` the owner key `<kind>/<namespace>/<name>`, `UID` the
tracker's uid label. The message is unchanged, so callers matching text still match. vela-agent tests for it with
`errors.As` and reports `StaleTracker` (4.6).

#### `apply.AdoptFrom`

`pkg/utils/apply/apply.go`:

```go
// AdoptFrom lets the applying owner take over objects controlled by an owner with one of keys,
// and only those. It must run before MustBeControlledBy.
func AdoptFrom(keys ...string) ApplyOption {
	return func(act *applyAction, _, _ client.Object) error {
		act.adoptFrom = append(act.adoptFrom, keys...)
		return nil
	}
}
```

`applyAction` gains `adoptFrom []string`. The one other change is the controlling-owner test in `MustBeControlledBy`:

```go
// pkg/utils/apply/apply.go, MustBeControlledBy
by := controllerOf(existing, owner.ControlledBy)
...
if by != "" && !sameOwner(by, key) && !slices.ContainsFunc(act.adoptFrom, func(k string) bool { return sameOwner(by, k) }) {
	return fmt.Errorf("existing object %s %s/%s is managed by other %s %s", ...)
}
```

How the controlling owner is read, all as on master:

1. `owner.ControlledBy(existing)`. For a Component this is `(*resourcetracker.Base).ControlledBy`, which reads
   `owner.oam.dev/kind`, `owner.oam.dev/namespace` and `owner.oam.dev/name` and returns `<kind>/<namespace>/<name>`, or
   `""` unless all three are set (`OwnerKeyFromLabels`).
2. If that is `""`, `apply.Config.LegacyControlledBy`. vela-core configures it (`pkg/utils/common/library.go`) to read
   `app.oam.dev/name` and `app.oam.dev/namespace` as `Application/<namespace>/<name>`.
3. `sameOwner` compares two keys as written, or after `CanonicalOwnerKey`, which prefixes a key with no kind with
   `DefaultOwnerKind` (`Application` in vela-core), so `default/shop` and `Application/default/shop` match.

So `adoptFrom: Application/default/shop` accepts an object labelled `owner.oam.dev/*` for that Application, or carrying
only its `app.oam.dev/name|namespace` labels. It does not widen anything else: an object with no owner at all is still
refused unless take-over applies, and one controlled by any other owner is still refused.

`AdoptFrom` moves no labels itself. The keeper stamps the adopting owner's labels on every manifest before applying it
(`h.owner.Stamp(manifest)` in `dispatch` and `StateKeep`): for a Component that is `owner.oam.dev/kind: Component`,
`owner.oam.dev/name` and `owner.oam.dev/namespace`, which overwrite the Application's values in the same keys. The
`app.oam.dev/*` labels are left as the manifest carries them, which for a payload object is what the hub rendered.

`resourcekeeper.Policies` gains the field that turns it on, and `policyApplyOptions` adds the option after take-over
(`pkg/resourcekeeper/owner.go`):

```go
	// AdoptFrom is the key of an owner whose resources this owner takes over in place, as a
	// Component does from the Application it replaces.
	AdoptFrom string
```

```go
	if h.policies.AdoptFrom != "" {
		opts = append(opts, apply.AdoptFrom(h.policies.AdoptFrom))
	}
```

vela-agent fills it from `spec.apply.adoptFrom` (`policies` in `component_controller.go`).

#### `resourcekeeper.Options`: `OwnObject`, `OwnRecord`, `BeforeDelete`, `ErrDeletePending`

`pkg/resourcekeeper/keeper_options.go`:

```go
	// OwnObject names the objects the owner makes for itself rather than on the requester's
	// behalf, which the keeper applies and deletes as itself whatever Requester says. It is
	// asked with the manifest being applied, or the live object being deleted. Default: none
	// (KubeVela: a dispatched Application's own Components and their payload Secrets).
	OwnObject func(context.Context, *unstructured.Unstructured) bool
	// OwnRecord is OwnObject asked of a tracked record, before its object is read: the keeper
	// reads the objects it names as itself. Default: none.
	OwnRecord func(context.Context, v1beta1.ManagedResource) bool
	...
	// BeforeDelete runs before the keeper deletes a resource, and holds the delete until it
	// reports ready: garbage collection leaves the resource for a later pass, and Delete
	// returns ErrDeletePending. It is not run when a resource is handed to another sharer or
	// released rather than deleted. Default: delete at once (KubeVela: Components get a
	// signed tombstone first).
	BeforeDelete func(ctx context.Context, obj *unstructured.Unstructured) (ready bool, err error)
}

// ErrDeletePending is returned by Delete when Options.BeforeDelete holds a delete.
var ErrDeletePending = errors.New("delete is waiting on BeforeDelete")
```

The identity helpers that replace master's blanket `asRequester` on each object (same file):

```go
// asOwnerOf acts as the keeper for an object the owner names as its own, else as the requester.
func (h *resourceKeeper) asOwnerOf(ctx context.Context, obj *unstructured.Unstructured) context.Context {
	if obj != nil && h.opts.OwnObject != nil && h.opts.OwnObject(asSelf(ctx), obj) {
		return asSelf(ctx)
	}
	return h.asRequester(ctx)
}

// asReaderOf acts as the keeper for a record the owner names as its own, else as the requester.
func (h *resourceKeeper) asReaderOf(ctx context.Context, mr v1beta1.ManagedResource) context.Context {
	if h.opts.OwnRecord != nil && h.opts.OwnRecord(asSelf(ctx), mr) {
		return asSelf(ctx)
	}
	return h.asRequester(ctx)
}
```

Both hooks are called with an `asSelf` context, so any read they make is the keeper's own. Where each is used:

| Place | Master | Now |
| --- | --- | --- |
| `dispatch`, each manifest | `asRequester` | `asOwnerOf(ctx, manifest)` |
| `StateKeep`, reading each record | whole pass `asRequester` | `asReaderOf(ctx, mr)` |
| `StateKeep`, re-applying a record | whole pass `asRequester` | `asOwnerOf(ctx, manifest)` |
| `StateKeep`, deleting an outdated (`Deleted`) record | whole pass `asRequester` | `asOwnerOf(ctx, live)`, after `BeforeDelete` |
| `StateKeep`, `cleanupStaleEntries` | whole pass `asRequester` | `asRequester` |
| GC `scan`, `Mark`, `deleteIndependentComponent`, `deleteManagedResource`, reading a record | `asRequester`, directly or through `Sweep`'s ctx | `asReaderOf(ctx, mr)` |
| GC `Sweep` | whole pass `asRequester` | no blanket identity; each delete picks its own |
| GC delete, explicit `Delete` | `asRequester` | `asOwnerOf(ctx, live)` |
| Writing ResourceTrackers, the conflict re-read in a delete | `asSelf` | `asSelf` (unchanged) |

`BeforeDelete` runs in `deleteManagedResource` (`pkg/resourcekeeper/gc.go`) after the two branches that delete nothing:
removing this owner from a shared resource's `app.oam.dev/shared-by` while another sharer remains, and releasing the
object (`mr.SkipGC`, `owner.Orphaning()`, or a `garbage-collect` orphan rule). Its outcomes:

| Caller | Hook error | Hook not ready | Hook ready |
| --- | --- | --- | --- |
| Garbage collection | returned, wrapped `before deleting resource <key>` | resource left; the tracker keeps its finalizer; `GarbageCollect` reports unfinished, so a later pass tries again | deleted |
| `ResourceKeeper.Delete` | returned | `errors.Wrapf(ErrDeletePending, "resource %s", key)` | deleted |
| `StateKeep`, outdated record | returned | skipped silently this pass | deleted |
| `DeleteManagedResource` (exported; `appkeeper.DeleteManagedResourceInApplication` wraps it) | never runs the hook (passes `nil`) | | |

`deleteManagedResourceWithRetry` now returns `(pending bool, err error)` and takes the hook as its last argument;
`deleteManagedResource` likewise. A conflict retry resets `pending`.

vela-agent sets none of the three: its `keeperOptions` sets only `Requester`, from `spec.requester`. The hub sets all three
for an Application that dispatches, when it has signing keys (`keeperOptions` in `component_dispatch_handler.go`): its
Components and payload Secrets are written as vela-core, and a Component's delete waits for its signed tombstone to be
observed.

`ResourceKeeper` also gains `TrackedComponentResources(component string) []v1beta1.ManagedResource` and
`ForgetTakenOver(context.Context, []v1beta1.ManagedResource) ([]v1beta1.ManagedResource, error)`, both used only by the
hub's handover (KEP-2.3).

---

## 4. Flows

### 4.1 What wakes the reconciler

| Trigger | Source | Notes |
| --- | --- | --- |
| Any change to a Component (spec, metadata or status) | `For(&v1alpha1.Component{})`, no predicate | Its own status writes wake it too; an unchanged status is a no-op update, so steady state is quiet |
| A change to the trust Secret `vela-component-trust` in the system namespace | `WatchesRawSource` on a cache of that one Secret (`ByObject` namespace + `metadata.name` field selector) | Enqueues every Component whose `Verified` is not `True` (`unverified`) |
| `RequeueAfter` | the reconciler | see 4.3 |
| Error return | controller-runtime rate limiter | apply errors, key read errors, tracker load errors |

Nothing watches the payload Secret or the resources vela-agent applied. A payload written after its Component is picked
up by the 10s payload recheck; a workload turning ready is picked up by the not-ready backoff.

### 4.2 Reconcile, in order

```mermaid
flowchart TD
    A[Get Component] -->|not found| Z0[forget unready entry, done]
    A --> B[Load trackers by owner labels]
    B -->|tracker of another UID| ST[staleTracker]
    B --> C[verify: signature, target cluster, revision]
    C -->|deletionTimestamp set| F[finalize]
    C -->|refusal| R[refused: Verified=False, event, requeue]
    C -->|ok| D[add finalizer]
    D -->|spec.delete| T[collectAll]
    D --> P[read and check payload]
    P -->|missing or mismatch| R
    P --> K[keeper: Dispatch on a new revision, StateKeep otherwise]
    K -->|error| E[Applied=False, write status, return error]
    K --> H[health and observe]
    H --> PR[PostDispatch render once workload healthy]
    PR --> H2[health and observe again, with post-rendered index]
    H2 --> G[GarbageCollect, only if PostRendered=True]
    G --> S[status.resources, write signed status, requeue]
```

Step by step (`component_controller.go`):

| # | Step | Reads | On failure |
| --- | --- | --- | --- |
| 1 | `Get` the Component | cache | not found: drop its `unready` entry, stop |
| 2 | `LoadTrackers` for owner `Component/<ns>/<name>`, UID, generation `spec.revision` | ResourceTrackers by `owner.oam.dev/*` labels | `OtherOwnerError`: `staleTracker` (4.6). Other error: returned |
| 3 | `verify`: `TrustedKeys(ctx)` then `keys.Verify(comp)` | trust Secret or accepted list, read live (4.8) | key read error: returned (retried). Signature errors: refusal `Unsigned`, `UntrustedKey` or `BadSignature` |
| 3b | `spec.target.cluster == r.Cluster` | | refusal `WrongCluster` |
| 3c | `spec.revision >= lastRevision(comp, trackers)` | status and tracker generations | refusal `StaleRevision` |
| 4 | Deleting? `finalize(comp, verifyErr == nil && spec.delete)` | | a non-refusal verify error is returned first, so a key read error never counts as a bare delete |
| 5 | Refused? `refused` | | 4.3 |
| 6 | `AddFinalizer` and `Update` | | returned |
| 7 | `spec.delete`: `collectAll` (4.5) | | |
| 8 | `apply`: set `Verified=True`, then `payload` | payload Secret through `Reader` (manager APIReader, never the cache) | refusal `PayloadMissing` or `PayloadMismatch` |
| 9 | `resourcekeeper.New(ctx, client, tracked(comp,false), policies(comp), keeperOptions(comp))` | | returned |
| 10 | `spec.revision > status.observedRevision`: `keeper.Dispatch(objs)`; else `keeper.StateKeep` | | `Applied=False` with `ApplyRejected` (Invalid, Forbidden, BadRequest) or `ApplyFailed`, status written, error returned |
| 11 | `observedRevision = spec.revision`, `Applied=True` | | |
| 12 | `reportHealth` with `spec.resources` | live objects | `WorkloadHealthy=Unknown EvaluationFailed` |
| 13 | `spec.postRender` set: `postRender` (4.7) then `reportHealth` again with the extended index. Unset: `PostRendered=True NoneDeclared` | | |
| 14 | `PostRendered=True`: `keeper.GarbageCollect` | | error returned (status not written that pass) |
| 15 | `Collected=True`, or `False Collecting` | | |
| 16 | `status.resources = appliedResources(index, keeper.GetAppliedResources())` | | |
| 17 | `writeStatus`: summarise, sign, `Status().Update` | | returned |
| 18 | Requeue (4.3) | | |

The payload checks in step 8, in order:

1. `spec.payload` nil: `PayloadMissing`, "component has no payload".
2. Secret `spec.payload.secretRef.name` in the Component's namespace cannot be read: `PayloadMissing`.
3. `spec.payload.format != "gzip+json/v1"`: `PayloadMismatch`.
4. `DecodePayload(secret.data["payload"], spec.payload.sha256)`: sha256 over the compressed bytes, gunzip capped at 64MiB,
   JSON list of objects. Any failure: `PayloadMismatch`.
5. `CheckIndex(objs, spec.resources)`: every object's identity and canonical-JSON sha256 must match an index entry, and
   every entry must be present. Failure: `PayloadMismatch`.
6. Any object with an `app.oam.dev/cluster` label: `PayloadMismatch`.

### 4.3 Requeue

| Outcome | Requeue |
| --- | --- |
| Refusal (`Unsigned`, `UntrustedKey`, `BadSignature`, `WrongCluster`, `StaleRevision`) | `Resync` (default 5m); the trust watch brings unverified ones back sooner |
| `PayloadMissing`, `PayloadMismatch` | `HealthRecheck` (default 10s): the hub writes the payload, then the Component, and rewrites both until they agree |
| Stale tracker | `Resync` |
| Collection unfinished while `PostRendered=True` | 1s |
| Not `Ready` for any other reason | `recheckAfter`: as long again as it has been not ready at this revision, at least 1s, at most `HealthRecheck`. Sequence 1s, 1s, 2s, 4s, 8s, 10s, 10s |
| `Ready` | `Resync`; forgets the not-ready start time |
| Tombstone collecting | 1s |
| Tombstone collected | none |

`Resync` and `HealthRecheck` are `Reconciler` fields; `setupAgent` sets neither, so vela-core always runs with 5m and
10s. The not-ready start times live in memory (`sync.Map` keyed by namespace/name, with the revision), so a restart or a
new revision starts the backoff again at 1s.

### 4.4 Resync is a full reconcile

A resync is a `RequeueAfter`, not a separate path. It runs every step above: trackers are reloaded, the signature is
verified against the keys read at that moment, target and revision are checked, the payload is read and checked again,
and only then does `StateKeep` re-apply what the current and root trackers record. A key the hub has stopped trusting
therefore refuses the Component at its next reconcile, whatever woke it.

### 4.5 Tombstones and deletion

```mermaid
sequenceDiagram
    participant Hub
    participant C as Component (spoke)
    participant A as vela-agent
    Hub->>C: revision N+1, spec.delete=true, signed
    C->>A: watch event
    A->>A: verify, keeper(deleting=true).GarbageCollect
    A->>C: Applied=False Deleting (requeue 1s) until finished
    A->>C: Applied=False Deleted, observedRevision=N+1
    Hub->>C: sees observedRevision >= revision, deletes it
    C->>A: deletionTimestamp set
    A->>A: verify, spec.delete: collectAll again (nothing left)
    A->>C: remove finalizer
```

`collectAll`:

- builds the keeper with `tracked(comp, true)` (the owner is deleting, so the current tracker is collected too);
- on a GC error: `Applied=False Deleting "tombstone: <err>"`, status written, error returned;
- clears `status.health`, `observed`, `sealedObserved`, `sealedWith`, `resources`;
- finished: `Applied=False Deleted "tombstone: resources collected"`, `observedRevision = spec.revision`;
- not finished: `Applied=False Deleting "tombstone: collecting resources"`, requeue 1s.

`finalize` on a Component with a deletion timestamp:

| Case | Action |
| --- | --- |
| No finalizer | nothing |
| Verified tombstone | `collectAll` until finished, then remove the finalizer |
| Anything else that is a refusal (unsigned, untrusted, bad signature, wrong cluster, stale, or no `spec.delete`) | `dropTrackers` (remove each tracker's finalizer, delete root, current and history trackers), warning event `DeletedWithoutTombstone` listing what the current tracker recorded, remove the finalizer. Resources stay, still carrying the owner labels |
| A non-refusal error verifying (trust read failed) | error returned, retried; nothing dropped |

A Component recreated with the same namespace and name has the same owner key, so it takes the left resources back.

### 4.6 Stale tracker

A tracker labelled with this Component's kind, namespace and name but another `owner.oam.dev/uid` belongs to an earlier
Component of that name. `staleTracker`:

- always records a warning event `StaleTracker`;
- deleted Component: removes the finalizer and lets it go, the tracker untouched;
- otherwise verifies signature, cluster and revision with no trackers; a refusal is reported as a refusal;
- else `Verified=True`, `Applied=False StaleTracker` with the message naming the tracker, requeue at resync.

### 4.7 PostDispatch on the agent

`postRender(ctx, comp, keeper, objs)` (`component/postrender.go`), called after the payload is applied and health
evaluated once:

1. `index` = `spec.resources`; `previous` = `spec.resources` plus what the last status reported for resources whose
   definition is a trait named by `spec.postRender.traits[].templates[0].name`.
2. Workload not healthy (`status.health` nil, or neither `workloadHealthy` nor `healthy`): `PostRendered=False
   WaitingForWorkload`, return `previous`. Nothing rendered, nothing collected.
3. Find the workload (role `output`, definition kind `Component`) and the component's own outputs (role `outputs.<n>`) in
   the payload. No workload: `PostRendered=False NoWorkload`, event.
4. Read the live workload (`r.Client.Get`). Error: returned (retried).
5. `componentdispatch.PostRender(spec.postRender, withLiveStatus(rendered, live), outputs)`: the workload as rendered with
   the live `.status` copied in is `context.output`. Error: `PostRendered=False RenderFailed`, event.
6. Any rendered object with `app.oam.dev/cluster`: `RenderFailed`, event.
7. Index each rendered object (`IndexEntry`), role `outputs.<trait-resource label>`, definition `{Trait, templates[0].name}`.
8. `keeper.Dispatch(rendered)`: the same keeper and tracker as the payload. Error: `PostRendered=False` with
   `ApplyRejected` or `ApplyFailed`, event.
9. `PostRendered=True PostRendered`; return the extended index.

On every failure path after step 2 the function returns `previous`, so what was applied stays and stays reported.

`componentdispatch.PostRender` renders as the hub renders a trait:

| Step | Shared function |
| --- | --- |
| Context from `spec.postRender.context`, numbers kept as written (`json.Decoder.UseNumber`) | `process.NewContext` |
| Workload as base, outputs as auxiliaries | `model.NewBase`, `model.NewOther` |
| Refuse templates beyond the CUE standard library, or with a top-level `processing` | `CheckPostRenderable` |
| Render each trait with its ancestors (`templates[1:]`) | `definition.NewTraitAbstractEngineWithTypeLabel(templates[0].name, trait.type, ancestors...)` |
| Labels on outputs | `definition.TraitOutputs` |
| Name an unnamed output | `util.NameTraitOutput(obj, context.name)` |
| Contract labels, inherited annotations less filtered keys | `util.AddLabels(trait.labels)`, `util.InheritAnnotations(obj, trait.annotations, trait.filterAnnotationKeys)` |
| Namespace | `spec.postRender.namespace` if set, else `util.SetDefaultNamespace(obj, context.namespace)` (never on a `Namespace`) |

How `spec.postRender.context` becomes the render context (`pkg/componentdispatch/postrender.go`):

```go
func PostRender(ctx context.Context, spec *v1alpha1.ComponentPostRender, workload *unstructured.Unstructured,
	outputs map[string]*unstructured.Unstructured) ([]PostRendered, error) {
	data, err := decodeObject(spec.Context)
	if err != nil {
		return nil, fmt.Errorf("context: %w", err)
	}
	str := func(k string) string { s, _ := data[k].(string); return s }
	pctx := process.NewContext(process.ContextData{Ctx: ctx, Data: data, Name: str(velaprocess.ContextName),
		Namespace: str(velaprocess.ContextNamespace), WorkflowName: str(velaprocess.ContextWorkflowName),
		PublishVersion: str(velaprocess.ContextPublishVersion)})
	...
```

1. `decodeObject` reads the raw JSON into a `map[string]interface{}` with `json.Decoder.UseNumber`, so numbers are
   `json.Number`. An absent or empty context is an empty map. A context that is not a JSON object fails the render with
   `context: <err>` (`RenderFailed`). Each trait's `parameter` is decoded the same way.
2. `process` here is `github.com/kubevela/workflow/pkg/cue/process` (v0.8.0), not kubevela's `pkg/cue/process`
   wrapper, so nothing is added to the map: no `appName` push, no policy `custom` data, no render scope. The map is
   passed whole as `ContextData.Data`, and every key in it is `context.<key>` in the templates. What is in it is the
   hub's choice: `postRenderContext` (`component_postrender.go`) ships the component's whole render context
   (`BaseContextFile`'s `context`) less `output`, `outputs` and `traitType`.
3. `NewContext` then pushes `name`, `namespace`, `workflowName` and `publishVersion` into that same map, from the string
   values `str` read out of it. A key whose value is not a string is therefore overwritten with `""`.
4. The workload (with its live `.status`) is set as the base, so it is `context.output`; the component's own outputs are
   appended as auxiliaries, so they are `context.outputs.<name>`.
5. Per trait, `renderTrait` pushes `context.traitType` = `templates[0].name` before completing the template.

Where the finishing functions came from. Each was code inside the Application render on upstream master, moved out
unchanged in behaviour; master's callers now call the shared function:

| Shared function (branch) | Extracted from (upstream master) |
| --- | --- |
| `util.NameTraitOutput(trait, component)`, `pkg/oam/util/trait_output.go` | the unnamed-trait branch of `(*Appfile).assembleTrait`, `pkg/appfile/appfile.go` |
| `util.InheritAnnotations(obj, inherited, drop)`, same file | the merge, filter and last-applied rules of `(*Appfile).filterAndSetAnnotations`, `pkg/appfile/appfile.go` (the `publishVersion` keep for a rendered Application stays there) |
| `util.SetDefaultNamespace(obj, namespace)`, same file | `(*Appfile).setNamespace`, `pkg/appfile/appfile.go` |
| `definition.TraitOutput(common, assist)`, `pkg/cue/definition/template.go` | the per-assist labelling loop in `evalWorkloadWithContext`, `pkg/appfile/appfile.go` |
| `definition.TraitOutputs(ctx, assists)`, same file | new: `TraitOutput` over each assist, with `GetCommonLabels(GetBaseContextLabels(ctx))`; only vela-agent calls it |
| `definition.NewTraitAbstractEngineWithTypeLabel` | not extracted: already on master in `pkg/cue/definition/template.go`, unchanged |

Signatures:

```go
// pkg/oam/util/trait_output.go
func NameTraitOutput(trait *unstructured.Unstructured, component string)
func InheritAnnotations(obj *unstructured.Unstructured, inherited map[string]string, drop []string)
func SetDefaultNamespace(obj *unstructured.Unstructured, namespace string)

// pkg/cue/definition/template.go
func TraitOutputs(ctx process.Context, assists []process.Auxiliary) ([]*unstructured.Unstructured, error)
func TraitOutput(common map[string]string, assist process.Auxiliary) (*unstructured.Unstructured, error)
func NewTraitAbstractEngineWithTypeLabel(name, typeLabel string, ancestors ...inherit.Level) AbstractEngine
```

Rendering runs on every reconcile that reaches step 5: every recheck and resync. An unchanged render applies nothing,
since `Dispatch` carries `apply.NotUpdateRenderHashEqual()`, which skips an object whose `oam.dev/render-hash` label is
unchanged.

### 4.8 What this cluster trusts (`SecretKeySource`)

Both `TrustedKeys` and `SealingKeys` go through `secret(ctx)`, reading with the manager's APIReader (never cached) in
the controller namespace:

```mermaid
flowchart TD
    A[ConfigMap vela-component-trust-root] -->|absent| B[trust Secret vela-component-trust as written]
    A -->|present| C[accept]
    C --> D[read vela-component-trust-accepted]
    D -->|does not verify under root| D2[drop it: accepted = none]
    D --> E[proposed = vela-component-trust]
    E -->|absent| R[use accepted]
    E -->|signature fails| R
    E -->|version older than accepted| R
    E -->|version equal| R
    E -->|newer, or none accepted| W[write proposed data into accepted, use it]
```

No Secret at all: no keys, and every Component is refused `UntrustedKey` with "(this cluster trusts no hub keys yet)".
Sealing keys come from the same list as signing keys, so a list the root did not sign can swap neither.

Data keys:

| Object | Key | Value |
| --- | --- | --- |
| Secret `vela-component-trust` / `vela-component-trust-accepted` | `<keyID>` | raw 32-byte Ed25519 public key |
| | `<keyID>.seal` | raw 32-byte X25519 public key |
| | `trust.version` | decimal |
| | `trust.root` | root ID |
| | `trust.signature` | raw Ed25519 signature over the trust-list message |
| ConfigMap `vela-component-trust-root` | `root.id`, `root.pub` | root ID, base64 Ed25519 public key |
| Secret `vela-agent-status-key` | `key.seed`, `key.id` | 32-byte seed, `agent-<6 hex>` |
| ConfigMap `vela-agent-status-key` | `key.id`, `key.pub` | ID, base64 public key |

The trust-list message is `"vela-component-trust/v1\n" + version + "\n"` then one `key=base64(value)\n` per non-`trust.`
entry, sorted by key.

### 4.9 Health and observe

`reportHealth(ctx, comp, index)`:

- maps `spec.health` onto master's `componenthealth.Spec` (`healthSpec`, `healthSubject`; table below);
- `componenthealth.Evaluate(ctx, r.Client, spec)`, plain CUE, no providers;
- error (including a parameter that is not JSON): `status.health = nil`, `WorkloadHealthy=Unknown EvaluationFailed`;
- else `WorkloadHealthy` from `workloadHealthy || healthy`, and `TraitsHealthy` from each trait's `healthy`
  (`NoneDeclared` when `spec.health.traits` is empty);
- then `observe`.

`pkg/componenthealth` and `pkg/cue/definition/health` are unchanged from master. The mapping
(`component/health.go`):

| `spec.health` (KEP-2.1 type) | `componenthealth.Spec` / `health.StatusRequest` |
| --- | --- |
| `context` (`map[string]string`) | `Spec.Context`, as is |
| `workload` (nil allowed) | `Spec.Workload` (nil when absent) |
| `traits[i]` | `Spec.Traits[i]` = `componenthealth.Trait{Type: traits[i].type, Subject: ...}`, in order |
| subject `healthPolicy`, `customStatus`, `details` | `StatusRequest.Health`, `.Custom`, `.Details` |
| subject `ancestors[j]` | `StatusRequest.Ancestors[j]` = `health.Snippets{Health, Custom, Details}`, same order (nearest parent first) |
| subject `parameter` (`RawExtension`) | `StatusRequest.Parameter`, by `json.Unmarshal` into `map[string]interface{}`; absent or empty leaves it nil. Not JSON (or not an object): `workload: parameter: <err>` or `trait <type>: parameter: <err>`, `EvaluationFailed` |
| resources, workload subject | `Subject.Output` = the index entry with role `output` and a `Component` definition; `Subject.Outputs[<n>]` = each entry with a `Component` definition and role `outputs.<n>` |
| resources, trait subject `<type>` | entries whose definition is a `Trait` with `type == <type>`: role `outputs.<n>` into `Subject.Outputs[<n>]`; a trait has no `Output` |

Each resource becomes `componenthealth.ResourceRef{APIVersion, Kind, Namespace, Name}`. The index is `spec.resources`
on the first evaluation and `spec.resources` plus the post-rendered entries on the second (4.7), so a PostDispatch
trait's outputs are found by the same rule.

```go
// pkg/controller/core.oam.dev/v1alpha1/component/health.go
func healthSubject(s v1alpha1.ComponentHealthSubject, resources []v1alpha1.ComponentResource, trait string) (componenthealth.Subject, error) {
	request := health.StatusRequest{Health: s.HealthPolicy, Custom: s.CustomStatus, Details: s.Details}
	for _, a := range s.Ancestors {
		request.Ancestors = append(request.Ancestors, health.Snippets{Health: a.HealthPolicy, Custom: a.CustomStatus, Details: a.Details})
	}
	if s.Parameter != nil && len(s.Parameter.Raw) > 0 {
		if err := json.Unmarshal(s.Parameter.Raw, &request.Parameter); err != nil {
			return componenthealth.Subject{}, fmt.Errorf("parameter: %w", err)
		}
	}
	...
}
```

Unlike PostDispatch, the health parameter is decoded without `UseNumber`, so its numbers reach CUE as `float64`.

`observe` rebuilds `observed`, `sealedObserved` and `sealedWith` from nothing on each call:

| Case | Result |
| --- | --- |
| No resource with the role, or it cannot be read | left out |
| Several resources with the role | the workload's (`Component` definition) wins over a trait's |
| Path not found | left out |
| Empty path | the whole object, without `metadata.managedFields` |
| Not sensitive | `observed[role][name] = value` (JSON) |
| Sensitive | JSON of the value sealed with `SealingKeys.Seal(spec.signature.keyID, raw)` into `sealedObserved[role][name]`; `sealedWith = spec.signature.keyID` |
| Sensitive, no sealing key for that ID | left out, warning event `CannotSeal` |

Paths are client-go JSONPath with missing keys allowed; a path that does not parse is left out.

Which observations are sensitive is the hub's decision, not vela-agent's: vela-agent seals exactly the entries with
`sensitive: true`. The hub sets it when the resource carrying the role is a `Secret` (`observeAll` in
`component_dispatch.go`, `Sensitive: kinds[role] == "Secret"`). No `+sensitive` marker exists in the code.

### 4.10 Status write

`writeStatus` runs `summarise`, clears `status.signature`, signs if `StatusKey` is set (always, in vela-core), then
`Status().Update`. `summarise`:

1. `observedGeneration = metadata.generation`.
2. Walk the stages in order. The first stage that is absent or not `True` is the stop; every stage after it is set to
   `Unknown NotReached ""`. (An absent first stage is set to `NotReached` and becomes the stop.)
3. `Healthy`: `True Healthy <health.message>` when both health stages are `True`; else the first `False` of
   `WorkloadHealthy`, `TraitsHealthy`, with its reason and message; else `Unknown NotReached`.
4. No stop: `Ready=True Ready`, `Reconciling=False Ready`, `Stalled=False Ready`.
5. Stop: `Ready=False` with the stop's reason and message; `Stalled=True` if the reason is in the stalled set;
   `Reconciling=True` if not stalled and not `Deleted`. Both carry the stop's reason and message.

Every condition carries `observedGeneration = metadata.generation`.

### 4.11 Status signing

The key is created on first use by `EnsureAgentKey` (`LazyAgentKey.Get`), and once at start by a runnable in
`setupAgent` so a `--dispatch-only` join finds the public half before any Component arrives. A start-up failure is
logged, "Failed to publish vela-agent's status key", and retried on the first status write. A failure there fails the
write: "loading vela-agent's status key: <err>".

### 4.12 Admission

`ValidatingHandler.Handle` (`/validating-core-oam-dev-v1alpha1-components`, CREATE and UPDATE only):

| Request | Result |
| --- | --- |
| `userInfo.username` is a producer, or one of `userInfo.groups` is a `group:` producer | allowed |
| UPDATE with `oldObject.spec` semantically equal to `object.spec` | allowed (metadata changes, such as the finalizer) |
| CONNECT or DELETE (DELETE is never routed here) | allowed |
| No producers configured | denied: `"<user>" may not <verb> a Component: no producers are configured (--component-producers)` |
| Otherwise | denied: `"<user>" may not <verb> a Component: only its producers may (<sorted producers, comma-separated>)` |

`<verb>` is `create` or `change the spec of`. The rule names the `components` resource only, so status writes (the
`components/status` subresource) are not seen by it. Deletes are left to RBAC: a bare delete leaves resources in place.

### 4.13 Starting as vela-agent

| | `--agent-only=false`, gate on (hub) | `--agent-only=true` (spoke) |
| --- | --- | --- |
| Checks | `Agent.Validate`; every required CRD, plus `requiredcrds.Agent` | `Agent.Validate`; `requiredcrds.Agent` only (`components` v1alpha1, `resourcetrackers` v1beta1) |
| Cache | `cache.BuildCache` with Application indexes and sharding | plain `ctrlcache.New` |
| CUE | as configured | external packages and their watch forced off before `SyncToCUEGlobals` |
| Controllers | everything, then in `prepareRun` `setupComponentDispatch`: `setupAgent` and the `TrustPusher` | health checks and `setupAgent` only |
| Skipped | | authentication setup, HTTP deny lists, every other controller, the application monitor |
| Log | "Setting up Component dispatch" | "Running as vela-agent only" with the cluster |

`setupAgent`: with webhooks on, parse `--component-producers` and register the handler (log "Registering the Component
admission webhook" with the producers); build the `LazyAgentKey` in the controller namespace; register the reconciler
with `StatusKey`, `Client = mgr.GetClient()`, `Keys = SecretKeySource{Reader: APIReader, Writer: Client, Namespace}`,
`TrustNamespace = namespace`, `Cluster = --agent-cluster-name`. `SetupWithManager` fills what is left unset: `Reader =
mgr.GetAPIReader()` and a recorder named `vela-agent`.

The controller namespace is `resolveControllerNamespace(coreOptions.Server.LeaderElectionNamespace)`, master's function
in `cmd/core/app/server.go`, unchanged:

```go
// cmd/core/app/server.go
func resolveControllerNamespace(leaderElectionNamespace string) string {
	if ns := strings.TrimSpace(os.Getenv("POD_NAMESPACE")); ns != "" {
		return ns
	}
	if ns := strings.TrimSpace(leaderElectionNamespace); ns != "" {
		return ns
	}
	return "vela-system"
}
```

So: the `POD_NAMESPACE` environment variable, whitespace trimmed, if not empty; else `--leader-election-namespace`
(default `""`), trimmed, if not empty; else `vela-system`. The chart sets `POD_NAMESPACE` from the pod's
`metadata.namespace`, so an installed vela-agent always uses its release namespace. `setupAgent` and the hub's
`TrustPusher` both call it, so the trust objects, the status key and the trust Secret cache all live there.

How the cluster name is known: only from `--agent-cluster-name` (chart `agent.clusterName`, default `local`, which is
also `multicluster.ClusterLocalName`, so the hub's own vela-agent needs nothing set). Nothing checks it against the
name the hub joined the cluster with; a mismatch shows up as `WrongCluster` on every Component.

### 4.14 Requester impersonation

`keeperOptions` sets `Requester` to `request.WithUser(ctx, &user.DefaultInfo{Name: spec.requester.user, Groups:
spec.requester.groups})`. vela-core's REST config is wrapped with `auth.NewImpersonatingRoundTripper`, which turns that
context user into impersonation headers. The keeper then:

| Operation | Identity |
| --- | --- |
| Apply (Dispatch, StateKeep), delete (GC, outdated records) | requester (`asOwnerOf`; vela-agent sets no `OwnObject`) |
| Reading a tracked record before GC or state-keep | requester (`asReaderOf`; no `OwnRecord`) |
| Writing ResourceTrackers | vela-agent itself (`asSelf`) |
| A conflict refresh during delete | vela-agent itself |

No requester: vela-agent acts as its own ServiceAccount. A refused write is reported on `Applied` (or `PostRendered` for
a PostDispatch output) as `ApplyRejected`, the API server's Forbidden message naming what was refused. A refused delete
during a tombstone is on `Applied` as `Deleting "tombstone: <err>"`. A refused delete while collecting an earlier
revision is returned as the reconcile error with no status write (4.2 step 14).

---

## 5. Settings

### Feature gate and flags

| Name | Default | Meaning |
| --- | --- | --- |
| `EnableComponentDispatch` (gate, Alpha) | `false` | Runs vela-agent; on the hub also the trust push |
| `--agent-only` | `false` | Run vela-agent and nothing else. Refused without the gate: "--agent-only needs the EnableComponentDispatch feature gate" |
| `--agent-cluster-name` | `local` | This cluster's name as the hub addresses it. Empty refused: "--agent-cluster-name cannot be empty" |
| `--component-producers` | none | Usernames and `group:<name>` entries that may create Components and change their spec. A `group:` with no name: "component producer \"group:\" names no group" |
| `--component-signing-key-max-age` | `0` | Hub only (KEP-2.5). Negative refused |

### Chart values

| Value | Default | Renders |
| --- | --- | --- |
| `featureGates.enableComponentDispatch` | `false` | `--feature-gates=EnableComponentDispatch=<v>`; the Component webhook entry |
| `agent.only` | `false` | `--agent-only=<v>`; with it the chart renders only the objects listed under RBAC below, the Deployment, the webhook Service and a ValidatingWebhookConfiguration holding the Component entry alone. `kubevela.multicluster` is false under it, so no `--enable-cluster-gateway` |
| `agent.clusterName` | `local` | `--agent-cluster-name=<v>` |
| `agent.producers` | `[]` | appended to `--component-producers=system:serviceaccount:<release ns>:<vela-core SA>` |
| `componentDispatch.signingKeyMaxAge` | `""` | `--component-signing-key-max-age=<v>` when set |

`agent.only` without the gate fails the render: "agent.only needs featureGates.enableComponentDispatch: vela-agent
applies the Components a hub dispatches, and the gate turns it on". Every CRD still installs (Helm installs `crds/`
whole). With `agent.only`, `templates/NOTES.txt` prints, exactly:

```text
This cluster runs vela-agent only, as cluster "{{ .Values.agent.clusterName }}". It applies the Components a
hub dispatches here and reconciles nothing else: an Application created on this cluster is accepted
but never deployed. Every KubeVela CRD is installed, since Helm installs a chart's CRDs whole; only
Component and ResourceTracker are used. For just those two, install with --skip-crds and apply
crds/core.oam.dev_components.yaml and crds/core.oam.dev_resourcetrackers.yaml yourself.
```

It also leaves out NOTES.txt's identity-key notes and its security recommendation (both guarded by `not
.Values.agent.only`).

### Webhook

| Where | Name | Path | Operations | Failure policy |
| --- | --- | --- | --- | --- |
| Chart | `validating.core.oam-dev.v1alpha1.components` | `/validating-core-oam-dev-v1alpha1-components` | CREATE, UPDATE | Fail (through `kubevela.webhookFailurePolicy`) |
| `hack/debug-webhook-setup.sh` | `component.core.oam.dev` | same | CREATE, UPDATE | Fail |
| Go | `componentwebhook.Path` | same | | |

### RBAC

`agent.only` adds no RBAC of its own and removes none: vela-agent runs as vela-core's ServiceAccount with the objects
`templates/kubevela-controller.yaml` renders for any install. With the default values (`authentication.enabled: false`,
`sharding.enabled: false`), `helm template` with `agent.only=true` renders these, all in the release namespace (which is
also `systemDefinitionNamespace` by default):

| Kind | Name | Grants |
| --- | --- | --- |
| ServiceAccount | `<fullname>` | |
| ClusterRoleBinding | `<fullname>:manager-rolebinding` | ClusterRole `cluster-admin` to the ServiceAccount |
| Role | `<fullname>:source-cache` (in `systemDefinitionNamespace`) | `secrets`: get, list, watch, create, update, delete |
| RoleBinding | `<fullname>:source-cache` | that Role to the ServiceAccount |
| Role | `<fullname>:leader-election-role` | `configmaps`: get, list, watch, create, update, patch, delete; `configmaps/status`: get, update, patch; `events`: create |
| RoleBinding | `<fullname>:leader-election-rolebinding` | that Role to the ServiceAccount |
| Role | `<fullname>:template-reader-role` | `configmaps`: get, list, watch; `configmaps/status`: get |
| RoleBinding | `<fullname>:template-reader-binding` | that Role to Group `template-reader` |

With `authentication.enabled: true` the ClusterRoleBinding is `<fullname>:manager-authentication-rolebinding`, binding
ClusterRole `<fullname>:manager` (also rendered) in place of `cluster-admin`. That role grants `*` on the
`core.oam.dev`, `terraform.core.oam.dev`, `prism.oam.dev`, `standard.oam.dev` and `config.oam.dev` groups,
`impersonate` on users, groups and serviceaccounts, write on Secrets, ConfigMaps, events, leases and
controllerrevisions, read only on namespaces, services, deployments and replicasets, plus the control-plane rules
listed in the template (apiservices, webhook configurations, token and access reviews). It grants no write on workload
kinds, so under it vela-agent can apply a Deployment, say, only by impersonating a `spec.requester` allowed to. With
`sharding.enabled` and authentication both on, the `shard-scheduler` Role and RoleBinding render too. The chart test
(`agent_chart_test.go`) checks the set of template and kind pairs, not this list.

Impersonating a requester needs `impersonate` on users and groups, which both `cluster-admin` and `<fullname>:manager`
cover.

### Finalizer, labels, annotations, names

| Item | Value |
| --- | --- |
| Component finalizer | `component.oam.dev/resource-tracker` |
| Tracker names | root `<namespace>-<name>`, versioned `<namespace>-<name>-v<spec.revision>` (`spec.applicationGeneration = revision`) |
| Tracker labels | `owner.oam.dev/kind: Component`, `owner.oam.dev/name`, `owner.oam.dev/namespace`, `owner.oam.dev/uid`; no `app.oam.dev/name` |
| Labels stamped on applied resources | `owner.oam.dev/kind`, `owner.oam.dev/name`, `owner.oam.dev/namespace` (no uid), plus the applicator's `oam.dev/render-hash` and `app.oam.dev/last-applied-configuration`; the hub's own labels arrive in the payload |
| Owner key (shared-resource sharer, `adoptFrom`) | `Component/<namespace>/<name>`, written into `app.oam.dev/shared-by` |
| Payload data key, format | `payload`, `gzip+json/v1`; compressed cap 900KiB (hub), decompressed cap 64MiB (agent) |

### Conditions

Stage conditions, in order:

| Type | Status | Reason | Message | Set by |
| --- | --- | --- | --- | --- |
| `Verified` | True | `Verified` | "" | `apply`, `staleTracker`, `collectAll` |
| | False | `Unsigned` | `component is not signed` | `verify` |
| | False | `UntrustedKey` | `component is signed by an untrusted key: "<id>"`, plus ` (this cluster trusts no hub keys yet)` with none | `verify` |
| | False | `BadSignature` | `component signature does not verify under key "<id>"`, or `...: signature is not base64` | `verify` |
| | False | `WrongCluster` | `component is addressed to cluster "<target>", this is "<cluster>"` | `verify` |
| | False | `StaleRevision` | `revision <n> is older than revision <m>, already applied` | `verify` |
| | False | `PayloadMissing` | `component has no payload`; `reading payload secret <name>: <err>` | `payload` |
| | False | `PayloadMismatch` | `payload format "<f>" is not "gzip+json/v1"`; `component payload does not match its digest: sha256 <got>, signed <want>`; `decompressing payload: ...`; `decoding payload: ...`; `component payload does not match its resource index: <problems>` (each `<Kind> <ns>/<name> is not in the index`, `... differs from its indexed hash` or `... is indexed but not in the payload`, sorted, `; `-joined); `<Kind> <ns>/<name> names cluster "<c>": a Component's resources apply only where it is delivered` | `payload` |
| `Applied` | True | `Applied` | "" | `apply` |
| | False | `ApplyFailed` / `ApplyRejected` | the keeper's error | `apply` |
| | False | `StaleTracker` | `ResourceTracker <rt> belongs to an earlier Component <name> (uid <uid>): delete it to let this one apply` | `staleTracker` |
| | False | `Deleting` | `tombstone: collecting resources`, or `tombstone: <err>` | `collectAll` |
| | False | `Deleted` | `tombstone: resources collected` | `collectAll` |
| `WorkloadHealthy` | True | `WorkloadHealthy` | health message | `setHealthStages` |
| | False | `WorkloadUnhealthy` | health message | |
| | Unknown | `EvaluationFailed` | the error, e.g. `workload: parameter: ...` | |
| `PostRendered` | True | `PostRendered` or `NoneDeclared` | "" | |
| | False | `WaitingForWorkload` | `waiting for the workload to be healthy` | `postRender` |
| | False | `NoWorkload` | `PostDispatch traits render against the workload, and this Component applies none` | |
| | False | `RenderFailed` | the render error (e.g. `<template> imports "<path>": vela-agent renders PostDispatch traits with the CUE standard library only`, `<template> uses processing: vela-agent does not make calls for a PostDispatch trait`, `trait <t> has no template`), or `<Kind> <name> names cluster "<c>": a Component's resources apply only where it is delivered` | |
| | False | `ApplyFailed` / `ApplyRejected` | the keeper's error | |
| `TraitsHealthy` | True | `TraitsHealthy` or `NoneDeclared` | "" | |
| | False | `TraitUnhealthy` | `<type>: <message>` per unhealthy trait, `; `-joined | |
| `Collected` | True | `Collected` | "" | `apply` |
| | False | `Collecting` | `collecting what earlier revisions applied` | `apply` |
| any stage after the stop | Unknown | `NotReached` | "" | `summarise` |

Summary conditions:

| Type | Rule |
| --- | --- |
| `Healthy` | 4.10 step 3 |
| `Ready` | True `Ready`, or False with the stop's reason and message |
| `Stalled` | True when the stop's reason is one of `Unsigned`, `UntrustedKey`, `BadSignature`, `WrongCluster`, `StaleRevision`, `StaleTracker`, `ApplyRejected`, `EvaluationFailed`, `RenderFailed`, `NoWorkload` |
| `Reconciling` | True for every other stop reason except `Deleted`: `PayloadMissing`, `PayloadMismatch`, `ApplyFailed`, `WorkloadUnhealthy`, `WaitingForWorkload`, `TraitUnhealthy`, `Collecting`, `Deleting`, `NotReached` |

`Ready`, `PostRendered`, `WorkloadUnhealthy` and `TraitUnhealthy` are declared in `pkg/componentdispatch` because the hub
reads them too.

### Events

Recorder `vela-agent`, all Warning, on the Component:

| Reason | Message | When |
| --- | --- | --- |
| `Unsigned`, `UntrustedKey`, `BadSignature`, `WrongCluster`, `StaleRevision`, `PayloadMissing`, `PayloadMismatch` | the refusal message | every refused reconcile |
| `StaleTracker` | as the condition | every stale-tracker reconcile |
| `DeletedWithoutTombstone` | `deleted without a signed tombstone; left in place: [<Kind> <ns>/<name> ...]` | bare delete |
| `CannotSeal` | `<role> <name> left out: unknown sealing key "<id>"` | sensitive observation with no sealing key |
| `PostRenderNoWorkload`, `PostRenderRenderFailed`, `PostRenderApplyFailed`, `PostRenderApplyRejected` | as the condition | PostDispatch failure |

No event is recorded for a successful reconcile or for a payload apply failure (the condition carries it). vela-agent
adds no metrics of its own; the signing-key gauges are the hub's.

---

## 6. Code that carries the design

Verification order, then the tombstone decision (`component_controller.go`):

```go
verifyErr := r.verify(ctx, comp, trackers)
if comp.DeletionTimestamp != nil {
	// Only a refusal is a bare delete: an error reading the keys is retried, since a
	// verified tombstone collects what a bare delete leaves.
	var ref *refusal
	if verifyErr != nil && !errors.As(verifyErr, &ref) {
		return ctrl.Result{}, verifyErr
	}
	return r.finalize(ctx, comp, verifyErr == nil && comp.Spec.Delete)
}
```

Replay floor from status and trackers (`component_controller.go`):

```go
func lastRevision(comp *v1alpha1.Component, trackers resourcetracker.Trackers) int64 {
	last := comp.Status.ObservedRevision
	for _, rt := range append([]*v1beta1.ResourceTracker{trackers.Current}, trackers.History...) {
		if rt != nil && rt.Spec.ApplicationGeneration > last {
			last = rt.Spec.ApplicationGeneration
		}
	}
	return last
}
```

Dispatch on a new revision, state-keep between (`component_controller.go`):

```go
apply := keeper.StateKeep
if comp.Spec.Revision > comp.Status.ObservedRevision {
	apply = func(ctx context.Context) error { return keeper.Dispatch(ctx, objs, nil) }
}
```

Collection waits for PostDispatch (`component_controller.go`):

```go
finished := false
if meta.IsStatusConditionTrue(comp.Status.Conditions, ConditionPostRendered) {
	if finished, _, err = keeper.GarbageCollect(ctx); err != nil {
		return ctrl.Result{}, err
	}
}
```

Not-ready backoff (`component_controller.go`):

```go
func (r *Reconciler) recheckAfter(comp *v1alpha1.Component, now time.Time) time.Duration {
	key := client.ObjectKeyFromObject(comp)
	v, ok := r.unready.Load(key)
	u, _ := v.(unreadyAt)
	if !ok || u.revision != comp.Spec.Revision {
		u = unreadyAt{revision: comp.Spec.Revision, since: now}
		r.unready.Store(key, u)
	}
	return min(max(now.Sub(u.since), time.Second), r.healthRecheck())
}
```

Owner identity for the keeper (`component_controller.go`):

```go
func tracked(comp *v1alpha1.Component, deleting bool) resourcetracker.Tracked {
	return resourcetracker.NewBase(resourcetracker.Owner{
		Kind: v1alpha1.ComponentKind, Namespace: comp.Namespace, Name: comp.Name, UID: comp.UID,
		Generation: comp.Spec.Revision, Deleting: deleting,
	})
}
```

What a spec signature covers (`pkg/componentdispatch/sign.go`): `"core.oam.dev/v1alpha1 Component\n"` followed by
canonical JSON of `{"namespace", "name", "spec"}` with `spec.signature` zeroed. Canonical JSON is the value marshalled,
decoded the way apimachinery decodes JSON (whole numbers as int64), null fields dropped from every object, then
marshalled again with sorted keys and no whitespace:

```go
func canonicalJSON(v interface{}) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var generic interface{}
	if err := utiljson.Unmarshal(data, &generic); err != nil {
		return nil, err
	}
	return json.Marshal(dropNulls(generic))
}
```

Each index entry's `sha256` is sha256 of that canonical JSON of the object; the payload digest is sha256 of the
compressed bytes.

What a status signature covers (`pkg/componentdispatch/status_sign.go`):

```go
func statusMessage(comp *v1alpha1.Component) ([]byte, error) {
	status := comp.Status.DeepCopy()
	status.Signature = nil
	raw, err := json.Marshal(status)
	...
	var v interface{}
	if err := utiljson.Unmarshal(raw, &v); err != nil { ... }
	canonical, err := json.Marshal(v)
	...
	return append([]byte("vela-component-status/v1\n"+string(comp.UID)+"\n"), canonical...), nil
}
```

`SignStatus` sets `status.signature = {keyID: <agent key ID>, value: base64(ed25519.Sign(key, message))}`.

The standard-library allow-list (`pkg/componentdispatch/postrender.go`): `crypto`, `encoding`, `html`, `list`, `math`,
`net`, `path`, `regexp`, `strconv`, `strings`, `struct`, `text`, `time`, `uuid`, matched on the first path segment of
each import. A top-level field labelled `processing` is refused.

Stable `status.resources` (`appliedResources`): the current tracker's records from `keeper.GetAppliedResources()`, each
given role and definition from the index (signed plus post-rendered), sorted by kind, namespace, name, so an unchanged
set writes the same status.

---

## 7. Rules that are easy to get wrong

| Rule | Why the obvious approach fails |
| --- | --- |
| `Dispatch` only on a new revision; `StateKeep` between | `Dispatch` skips an object whose render hash matches, so re-dispatching the same payload never corrects drift |
| The replay floor reads tracker generations as well as `status.observedRevision` | Status is writable by anyone with status RBAC, and backup tools drop it |
| Read the payload Secret with the APIReader | The cached client starts an informer on every Secret in the cluster, and can serve the previous revision's payload for a new Component, refused as a mismatch until the 5m resync |
| A missing or mismatched payload rechecks in 10s, not at resync | The hub writes the payload, then the Component, and rewrites both until they agree; there is no payload watch |
| Only a refusal is a bare delete | An error reading the trust Secret taken as "no tombstone" drops the trackers and orphans everything |
| A bare delete drops trackers but leaves resources and their owner labels | Leaving the trackers blocks the recreated Component (other UID) for ever; stripping labels stops it taking the resources back |
| A tracker of an earlier same-named Component is reported, not fatal, and never blocks deletion | Returning the error stopped every reconcile with only a log line, and the Component could not be deleted |
| Watch the trust Secret, through a cache of that one Secret | Without it a Component signed by a key not yet pushed waits 5m after join or rotation; a normal Secret watch would cache every Secret |
| The trust watch re-enqueues only Components not `Verified=True` | Re-queueing everything on every push is a thundering herd; verified ones re-verify at their next reconcile anyway |
| Collect only once PostDispatch has rendered on this revision | Until then what the traits rendered is tracked only by the previous revision's tracker, so collecting first deletes it and renders it again |
| While waiting to render, report the post-rendered resources from the last status | Otherwise `status.resources` loses their roles and definitions between revisions |
| Refuse payload and post-rendered objects carrying `app.oam.dev/cluster` | The keeper routes each object by that label, so it would apply somewhere other than where the Component was delivered |
| Post-render finishing uses the hub's functions | A copy drifted: a `Namespace` got a namespace, and a filtered annotation the template set itself survived. The hub ships `filterAnnotationKeys` so its list decides |
| Decode PostDispatch context and parameters with `UseNumber` | A float64 integer in CUE is not an int, and templates that compare with ints fail |
| Recheck a not-ready Component on a backoff | vela-agent watches nothing it applied; a flat 10s made most fast workloads wait the full 10s |
| Write every stage on every reconcile, `NotReached` after the stop | Otherwise a refusal leaves `Applied` or `WorkloadHealthy` `True` from the last revision |
| Stamp `observedGeneration` on status and every condition | The hub reads `Ready` only when its `observedGeneration` equals the Component's generation |
| Sign status over canonical JSON read the way the API server stores numbers, bound to the UID | Bytes as marshalled do not survive the API server's round trip; `UseNumber` breaks on a number past int64; without the UID a status can be replayed onto another Component |
| Seal to the key that signed the spec and record it in `sealedWith` | The hub opens with the matching key, and key retirement counts `sealedWith` as a holder |
| Sealing keys come from the accepted trust list, like signing keys | A swapped sealing key lets whoever swapped it read sealed values |
| An accepted list that no longer verifies under the pinned root is dropped | A re-pinned root would otherwise keep trusting the old root's keys |
| Agent-only gets a plain cache, its two CRDs, no external CUE packages, and no cluster-gateway flag | The full cache indexes Applications and the full CRD check wants all of them, so start-up failed on a spoke; with the gateway flag it waited for an APIService that never comes |
| The webhook never sees DELETE | With failurePolicy Fail, refusing non-producers hung namespace deletion and owner cascades for ever |
| Non-producers may change metadata | vela-agent manages its finalizer through the same API (the chart also lists vela-core's SA as a producer) |
| Trackers are written as vela-agent, resources as the requester | The requester has no rights on cluster-scoped ResourceTrackers |
| `--agent-cluster-name` must equal the name the hub joined the cluster with | Nothing else tells vela-agent its name; a mismatch refuses every Component as `WrongCluster` |

---

## 8. Interfaces with the other KEPs

| KEP | Direction | Through | Rule at the seam |
| --- | --- | --- | --- |
| 2.1 API | both read | `Component` types, CEL, `pkg/componentdispatch` constants | `payload` required unless `delete`; condition and reason names the hub reads live in `componentdispatch` |
| 2.3 hub | hub writes, agent reads | payload Secret `<component>-payload`, then the Component, signed, as a producer | The payload is written before the spec that names it; resources carry no `app.oam.dev/cluster`; `CheckPostRenderable` runs on the hub before a trait is shipped, and again on the agent |
| 2.3 hub | agent writes, hub reads | `status.observedRevision`, `Ready` (when its `observedGeneration` matches), `health`, `observed`/`sealedObserved`/`sealedWith`, `resources`, `PostRendered` | The hub phrases a non-health stop as `vela-agent on cluster <c>: <Reason>: <message>`; it deletes a tombstone once `observedRevision >= revision`; handover completes once the adopting revision is observed and `PostRendered=True` |
| 2.3 hub | hub only | `component.oam.dev/dispatched-at` annotation, `component.oam.dev/cluster` and `app.oam.dev/*` labels | vela-agent ignores them; it finds its trackers by owner labels |
| 2.3 handover | hub sets, agent applies | `spec.apply.adoptFrom` | Signed like the rest; the apply library accepts exactly that owner key |
| 2.4 dispatchers | none at run time | the Component in vela-agent's own cluster | vela-agent watches its own API and reports on the object only; how the Component arrived is invisible to it |
| 2.5 keys | hub writes, agent reads | `vela-component-trust`, `vela-component-trust-root`, `vela-component-trust-accepted` (agent writes) | Trust is read live on every reconcile; with a root pinned only root-signed lists count |
| 2.5 keys | agent writes, hub reads | `vela-agent-status-key` ConfigMap, `status.signature` | The agent always signs; the hub verifies only for clusters joined `--dispatch-only` |
| 2.5 retirement | hub reads | `spec.signature.keyID`, `status.sealedWith` | A key either names is still held |
| 2.15 Operations | none | | Every Operation step runs on the hub; nothing on a dispatched cluster runs them, and a pull-only cluster cannot be operated on |

---

## 9. Tests

Unit and envtest (`go test` needs `KUBEBUILDER_ASSETS`; the component package's `TestMain` starts envtest with the
`components` and `resourcetrackers` CRDs from `charts/vela-core/crds`):

| File | Covers |
| --- | --- |
| `component/component_controller_test.go` | apply and health; unhealthy; refusal applies nothing; older revision refused; GC between revisions; `status.resources`; drift corrected; bare delete leaves resources; tombstone collects all; tombstone observed only once collected; nested and whole-resource observation; sealing; unsealable value left out; `adoptFrom`; applies once the key is trusted (trust watch, real manager); tombstone waits for keys on a read error; stale tracker; payload read past the cache; PostDispatch once healthy; refused post-render; live status in the rendered workload; post-rendered resource kept across revisions |
| `component/status_test.go` | every stage of a ready Component; unhealthy is Reconciling; a refusal leaves nothing True from the last revision; stale tracker is Stalled; each PostDispatch stage; tombstone as Deleting; kstatus `status.Compute` agrees |
| `component/recheck_test.go` | backoff 1s, 1s, 2s, 4s, 8s, 10s, 10s; a new revision and a ready spell restart it |
| `component/requester_test.go` | applies as the requester (allowed applied, refused reported), as itself without one, collects as the requester |
| `component/status_key_test.go` | every status write is signed |
| `component/trust_test.go` | `TestTrustsOnlyAListThePinnedRootSigned`, `TestRefusesAnOlderTrustList`, `TestTrustsTheTrustSecretWithoutAPinnedRoot` (agent side); the rest is the hub's push |
| `webhook/.../component/validating_handler_test.go` | producers may write; others may not change spec; others may delete; others may change metadata; no producers refuses everyone; `ParseProducers` |
| `componentdispatch/postrender_test.go` | live workload read; unnamed output named as the hub does; override namespace; a Namespace gets none; filtered annotations dropped even when set by the output; inheritance chain; standard library only; refusals |
| `componentdispatch/status_sign_test.go` | a signed status verifies through the API server; one written by anyone else does not |
| `cmd/core/app/component_dispatch_test.go` | agent-only starts with only its CRDs; loads no external CUE packages |
| `cmd/core/app/agent_chart_test.go` | `agent.only` renders exactly seven template/kind pairs, with the Component webhook alone, CREATE and UPDATE, no gateway args; refuses without the gate; the hub chart unchanged; signing-key max age |
| `cmd/core/app/config/agent_test.go` | flags, gate requirement, max age |
| `pkg/webhook/core.oam.dev/register_paths_test.go` | the path agrees across Go, chart and debug script |

e2e (`test/e2e-multicluster-test/multicluster_component_dispatch_test.go`, label `component-dispatch`; the plain
multicluster target excludes it):

| Spec | Shows |
| --- | --- |
| delivers each placement as a Component, has vela-agent render its PostDispatch traits, and collects them on delete | apply on hub and worker, `expose` rendered by vela-agent in revision 1, `status.resources` definitions, `Ready`, `vela status --tree`, collection |
| reads a dispatched producer on another cluster | `spec.observe` round trip |
| keeps a control-plane-only trait's resources on the hub, in a Component of their own | the `-cp` Component applied by the hub's own vela-agent |
| hands an in-process component to vela-agent and back, keeping every resource | `adoptFrom`, UIDs kept |
| signs every Component with a new key on request, and retires the old one once none carries it | trust watch and re-sign |
| stops trusting a revoked key on every cluster at once, and signs its Components again | revocation |

How to run, on two kind clusters `kind-kind` (hub) and `kind-worker`, with the e2e image loaded into both:

```bash
make vela-cli
make e2e-setup-component-dispatch      # hub: gate + CEL; worker: agent.only, clusterName cluster-worker, producer kubernetes-admin
export PATH=$(pwd)/bin:$PATH
make e2e-component-dispatch-test       # ginkgo label-filter component-dispatch
```

Variables: `E2E_HUB_CONTEXT`, `E2E_WORKER_CONTEXT`, `E2E_WORKER_PRODUCER`, `E2E_IMAGE_REPOSITORY`, `E2E_IMAGE_TAG`; the
suite reads `E2E_WORKER_KUBECONFIG` (join kubeconfig, default `/tmp/worker.kubeconfig`) and, with
`E2E_DISPATCH_ONLY=true`, joins `--dispatch-only` (producer `system:serviceaccount:vela-system:vela-dispatch`), sending
its own worker reads through `E2E_WORKER_DIRECT_KUBECONFIG`. CI runs it as job `e2e-component-dispatch-tests` in
`.github/workflows/e2e-test.yml` (kind v1.37.0).

Live scenario on k3d (any two clusters on a shared Docker network work the same way):

```bash
k3d cluster create cd-hub    --network cd --no-lb --k3s-arg '--disable=traefik@server:0' --kubeconfig-update-default=false
k3d cluster create cd-worker --network cd --no-lb --k3s-arg '--disable=traefik@server:0' --kubeconfig-update-default=false
# build vela-core from this branch into an image and `k3d image import` it into both clusters
k3d kubeconfig get cd-hub > hub.yaml
k3d kubeconfig get cd-worker > worker.yaml
sed -E 's#server: https://[^ ]+#server: https://k3d-cd-worker-server-0:6443#' worker.yaml > worker-internal.yaml
KUBECONFIG=hub.yaml:worker.yaml make e2e-setup-component-dispatch-install \
  E2E_HUB_CONTEXT=k3d-cd-hub E2E_WORKER_CONTEXT=k3d-cd-worker E2E_WORKER_PRODUCER=system:admin \
  E2E_IMAGE_REPOSITORY=<repo> E2E_IMAGE_TAG=<tag>
KUBECONFIG=hub.yaml vela cluster join worker-internal.yaml --name cluster-worker -y
```

Then, on the hub:

```yaml
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: dispatch-web
  namespace: default
  annotations:
    app.oam.dev/dispatch: component
    app.oam.dev/cel-expressions: "true"
spec:
  components:
    - name: web
      type: webservice
      properties: {image: nginx:1.27-alpine}
      traits:
        - {type: scaler, properties: {replicas: 2}}
        - {type: expose, properties: {port: [80]}}
  policies:
    - {name: both, type: topology, properties: {clusters: ["local", "cluster-worker"], namespace: default}}
```

What to check:

```bash
KUBECONFIG=worker.yaml kubectl get components -A -o wide         # READY True, REVISION = OBSERVED
KUBECONFIG=worker.yaml kubectl get svc web -o jsonpath='{.metadata.labels.owner\.oam\.dev/kind}'   # Component: vela-agent rendered expose
KUBECONFIG=worker.yaml kubectl get resourcetrackers -l owner.oam.dev/kind=Component
KUBECONFIG=worker.yaml kubectl wait --for=condition=Ready components.core.oam.dev --all -A
KUBECONFIG=worker.yaml kubectl edit components.core.oam.dev -n default <name>   # change spec: refused by the webhook unless you are a producer
```

Delete the Application on the hub: each Component goes to `Applied=False Deleted`, then disappears with its resources.

---

## 10. Decisions

| Chosen | Rejected | Why |
| --- | --- | --- |
| The hub renders; vela-agent applies, tracks, collects and evaluates health | vela-agent renders from shipped definitions | Workflows and hub-only inputs stay where they are; one CUE engine |
| Phase 1 is vela-core in a mode (`--agent-only`), the hub running its own vela-agent for `local` | Hub-side Components applying remotely through the gateway | The controller is the same in every phase |
| One gate, `EnableComponentDispatch`, plus a per-Application annotation | Gate alone | Opt in per Application |
| Producers are a configured list (vela-core's SA by default), usernames and `group:` | Hard-coded vela-core; user-created Components | Pushes arrive as the joined identity |
| Signature over the whole spec, payload digest inside it | A separate signature on the Secret | One check covers both |
| Delete by signed tombstone; bare delete leaves resources | Finalizer plus RBAC | An unsigned delete would be a way to tear down anything vela-agent manages |
| Delete not guarded by the webhook | Producer-only delete | Fail-closed admission hung namespace deletion; the tombstone rule already makes a bare delete harmless |
| Stale tracker refuses apply, never blocks delete | Fatal error | Whoever deletes it decides what becomes of the resources |
| Watch the trust Secret through a single-object cache | Retrying `UntrustedKey` sooner | Applies the moment the push lands, without caching Secrets |
| Payload read past the cache; mismatch rechecks in 10s | Cached read; one Secret per revision | No cluster-wide Secret informer; one overwritten Secret kept |
| vela-agent renders PostDispatch traits in the same revision | Two revisions (render on the hub once healthy); a separate `-post` Component | The hub re-rendered on every reconcile and live Application annotations leaked into payloads |
| PostDispatch: CUE standard library only, no `processing`, checked on both sides | Providers on the agent | Providers would run with vela-agent's rights |
| Carry the requester and impersonate on the spoke | Hub writes payloads as vela-core after per-resource admission | The spoke's RBAC bounds what the Application may do there |
| Stage conditions plus kstatus summary, no phase | A phase field | `Ready`'s reason already says where a revision is |
| Not-ready backoff 1s doubling to 10s | Flat 10s | Fast workloads were seen up to 10s late |
| Pinned trust root and an accepted list, only when a root is pinned | Trusting the trust Secret as written, always | A compromised gateway could add its own key |
| Status signed by vela-agent, always; verified only for dispatch-only clusters | Signing only when asked | One code path; the hub decides what it needs |
| An unverified status is emptied by the hub, not rejected | Rejecting the write | It reads as not yet applied, so the hub waits rather than acting on a forgery |
| Chart `agent.only` keeps every CRD and says so in NOTES | A separate vela-agent chart; refusing Applications on the spoke | Helm installs `crds/` whole |

Still open:

- vela-agent as its own binary, image and chart (phase 2), and pull delivery (phase 3).
- `Resync` and `HealthRecheck` exposed as flags.
- PostDispatch outputs vela-agent renders are not run through the hub's per-resource admission check, which covers
  payload resources only.
- Component-level lifecycle workflows. (KEP-2.15 Operation steps run on the hub, so they are not open here.)
- The dispatch-only credential reads every Secret on the spoke (hub side, deferred).

---

## 11. Diagrams

The reconcile flow is in 4.2, trust acceptance in 4.8, tombstones in 4.5. Where a revision stands:

```mermaid
stateDiagram-v2
    [*] --> Refused: verify or payload fails
    [*] --> Applied: verified, applied
    Refused --> Applied: trust lands, payload agrees, new revision
    Applied --> WaitingForWorkload: workload unhealthy
    WaitingForWorkload --> PostRendered: workload healthy, traits render
    Applied --> PostRendered: no PostDispatch traits
    PostRendered --> Collecting: older revisions' resources remain
    Collecting --> Ready: collected, traits healthy
    PostRendered --> Ready: nothing to collect, traits healthy
    Ready --> Applied: new revision
    Ready --> Deleting: tombstone
    Deleting --> Deleted: everything collected
    Deleted --> [*]: hub deletes, finalizer released
```

---

## 12. Differences from the design

Checked against the README as it stands beside this file.

| README says | Code does |
| --- | --- |
| Apply Behaviour: "A refused apply or collection is reported on the Component's `Applied` condition, naming what was refused." | A refused payload apply is on `Applied` (`ApplyRejected`). A refused PostDispatch output is on `PostRendered` (`ApplyRejected`), with a `PostRenderApplyRejected` event. A refused delete while collecting an earlier revision is not reported on the Component at all: `GarbageCollect` returns the error, the reconcile returns it before `writeStatus`, so the stored status keeps its last write, and the rate limiter retries. A refused delete while collecting a tombstone is `Applied=False Deleting "tombstone: <err>"` |
