# KEP-2.3 implementation: the Application controller dispatching Components

This is the build reference for [KEP-2.3](README.md). The README is the design; this file says what the code on
`feat/component-dispatch` does, so that someone with upstream master and this folder could build the same thing, with
the same API, behaviour and messages. Where the README and the code differ, the code wins here and the difference is
listed at the end.

Component dispatch is a concept with a working prototype. Nothing here is a release promise.

The other halves: the `Component` API in [KEP-2.1](../2.1-core-api/README.md), vela-agent in
[KEP-2.2](../2.2-spoke-controller/README.md), delivery in [KEP-2.4](../2.4-dispatchers/README.md), keys and trust in
[KEP-2.5](../2.5-credential-model/README.md).

---

## 1. Status

| Part | Status |
| --- | --- |
| Opt-in: `EnableComponentDispatch` gate plus the `app.oam.dev/dispatch: component` annotation | Built |
| One delivery interface (`componentDelivery`), in-process or dispatched, picked per Application | Built |
| Packaging a rendered component as a signed `Component` and payload Secret, per placement | Built |
| Revision derived from the live Component, kept when the spec is unchanged | Built |
| Hub control-plane Component (`-cp`) for control-plane-only trait resources of a remote placement | Built |
| Admission checks on every carried resource before signing | Built |
| PostDispatch traits shipped in `spec.postRender`, rendered by vela-agent | Built (with refusals, see 5.6) |
| `$(component.x)` reads answered from `status.observed`, sealed values opened by the hub | Built |
| Health and status from `Component.status`; late-agent reporting (`ComponentNotApplied`) | Built |
| Pacing while waiting on vela-agent (render interval, health interval) | Built |
| Tombstone-first deletes through a keeper hook | Built |
| Handover both ways (in place, UIDs kept), `Handover` condition | Built |
| Re-signing on a key change, with a watch on the signing keys Secret | Built |
| Requester identity carried in `spec.requester`; hub writes its own objects as itself | Built |
| Trusting a dispatch-only cluster's status only when its vela-agent signed it (`trustStatus`) | Built |
| `vela status --tree` and VelaQL listing from `Component.status.resources` | Built (prism still shows the Component) |
| Policy labels and annotations re-dispatching (`apply-data-changes`) | Built |
| Terraform components | Refused at dispatch |
| A PostDispatch trait whose outputs another component reads | Refused at dispatch |
| A Go `Dispatcher` interface, OCM delivery, pull | Proposed (not built) |
| `Application.status.placements` | Proposed (not built) |
| `fromDependency`, `fromParameter`, `spec.parameters`, `ApplicationDefinition` | Proposed (not built here) |
| PostDispatch outputs held to the hub's admission checks | Not covered: vela-agent renders them |

---

## 2. Files

`git diff --stat upstream/master feat/component-dispatch` lists everything. These are the files this KEP's part adds or
changes, in the order to build them. The `Component` types (`apis/core.oam.dev/v1alpha1`), `pkg/componentdispatch`
(signing, payload, sealing, post-render) and vela-agent (`pkg/controller/core.oam.dev/v1alpha1/component`) belong to
KEP-2.1, 2.5 and 2.2 and must exist first.

| # | File | What it is for |
| --- | --- | --- |
| 1 | `pkg/oam/labels.go` | `component.oam.dev/cluster`, `component.oam.dev/control-plane-for`, `component.oam.dev/dispatched-at`, `app.oam.dev/dispatch`, `DispatchComponent` |
| 1 | `pkg/features/controller_features.go` | `EnableComponentDispatch` gate (Alpha, off) |
| 1 | `apis/types/event.go` | `ReasonWaitingForTombstone` |
| 2 | `pkg/utils/apply/apply.go` | `apply.AdoptFrom(keys...)`: the ownership check accepts objects controlled by one of those owner keys |
| 2 | `pkg/resourcekeeper/owner.go` | `Policies.AdoptFrom` (used by vela-agent), passed to `apply.AdoptFrom` |
| 2 | `pkg/resourcekeeper/keeper_options.go` | `Options.OwnObject`, `Options.OwnRecord`, `Options.BeforeDelete`, `ErrDeletePending`, `asOwnerOf`, `asReaderOf` |
| 2 | `pkg/resourcekeeper/gc.go`, `delete.go`, `dispatch.go`, `statekeep.go` | Route each read, apply and delete through `asOwnerOf` / `asReaderOf`; run `BeforeDelete` on every real delete |
| 2 | `pkg/resourcekeeper/containsresources.go`, `resourcekeeper.go` | `TrackedComponentResources` (every tracker, history included), `ForgetTakenOver` |
| 3 | `pkg/appkeeper/appkeeper.go` | `New(ctx, cli, app, with ...func(*resourcekeeper.Options))` so the handler can add its hooks |
| 4 | `pkg/appfile/appfile.go`, `pkg/oam/util/trait_output.go`, `pkg/cue/definition/template.go` | `Component.PostDispatchTraits`; trait-output finishing shared with vela-agent's post-render (`util.InheritAnnotations`, `util.NameTraitOutput`, `util.SetDefaultNamespace`, `definition.TraitOutput(s)`) |
| 5 | `application/component_dispatch.go` | Pure layer: `componentTarget` (name, labels, `controlPlane()`), `renderedComponent.packages()`, observations, `componentPackage.build(revision)`, `observedResources` |
| 5 | `application/component_postrender.go` | `postRenderSpec`: what vela-agent needs to render PostDispatch traits; the refusals |
| 5 | `application/component_dispatch_handler.go` | I/O layer: `dispatchComponent`, `componentDispatched`, `componentHealthCheck`, `admitRendered`, `deliver`, `liveComponent`, `reportComponentHealth`, `overdue`, keeper hooks (`ownObject`, `ownRecord`, `tombstoneFirst`), `trustStatus`, `observedObjects`, `resignComponents`, handover (`completeHandover`, `handOver`, `carrier`) |
| 5 | `application/component_delivery.go` | `componentDelivery` interface and its two implementations |
| 5 | `application/generator.go` | `checkComponentHealth` and `applyComponentFunc` call `delivery().health` / `delivery().apply`; `selectTraits` |
| 5 | `application/apply.go` | `AppHandler` fields; keeper built with `h.keeperOptions`; `Dispatch` passes `adoptFromContext`; in-process PostDispatch sets the OAM contract and adopts from Components |
| 5 | `application/revision.go` | `dispatchMode`, `withDispatchMode`: a change of mode is a new ApplicationRevision |
| 5 | `application/policy_rollout.go`, `application_policies.go` | `policyContextHashes(results, withMetadata)` |
| 5 | `application/live_output.go`, `component_reads.go`, `policy_hold.go` | No live workload read when dispatched; reads through `delivery().placementObjects`; held keeper gets the same hooks |
| 5 | `application/component_agent_wait.go` | `requeueOnAgent`, `waitOnlyOnAgent`: read only the waited-on Components between renders |
| 5 | `application/component_key_watch.go` | Watch the signing keys Secret; reconcile every dispatched Application on an active-key change or a removed key |
| 5 | `application/application_controller.go` | Reconciler fields, `Setup` wiring, `handoverAndStateKeep` and the `Handover` condition, tombstone waits in `Deleting`, `waitOnlyOnAgent` early return, `prunesOnRefresh` |
| 6 | `pkg/controller/core.oam.dev/oamruntime_controller.go`, `cmd/core/app/config/controller.go`, `cmd/core/app/server.go` | `Args.ComponentKeysNamespace` and the three durations; flags; the namespace is set only with the gate on |
| 7 | `pkg/componentdispatch/resources.go` (`ExpandComponents`), `references/cli/status.go`, `pkg/workflow/providers/query/collector.go`, `.../legacy/query/collector.go` | Tree and VelaQL list what a Component applied instead of the Component |

`application/` is `pkg/controller/core.oam.dev/v1beta1/application/`.

---

## 3. API and types

The hub writes the `Component` defined in KEP-2.1. The fields it fills, trimmed:

```go
// apis/core.oam.dev/v1alpha1/component_object_types.go
type ComponentSpec struct {
	Target ComponentTarget `json:"target"`            // {cluster: <placement cluster>}; "local" for the hub
	// +kubebuilder:validation:Minimum=1
	Revision int64 `json:"revision"`                  // see 5.3
	Delete bool `json:"delete,omitempty"`             // tombstone, see 4.5
	Resources []ComponentResource `json:"resources,omitempty"` // identity, role, definition, sha256 of each payload object
	Apply ComponentApply `json:"apply,omitempty"`     // apply-time policies, plus adoptFrom during a handover
	Health ComponentHealth `json:"health,omitempty"`  // context, workload and trait health CUE
	PostRender *ComponentPostRender `json:"postRender,omitempty"` // PostDispatch traits for vela-agent
	Observe []ComponentObservation `json:"observe,omitempty"`     // what component reads need
	Payload *ComponentPayload `json:"payload,omitempty"` // {secretRef: {name}, format: gzip+json/v1, sha256}
	Requester *ComponentRequester `json:"requester,omitempty"` // {user, groups}; absent when the app acts as the controller
	Signature ComponentSignature `json:"signature"`   // the hub's, over namespace, name and spec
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

What the hub writes where:

| Field | Filled from |
| --- | --- |
| `metadata.name` | `componentTarget.name()` (5.1) |
| `metadata.namespace` | the placement namespace (topology override, else the Application's); a `-cp` Component lives in the Application's namespace on the hub |
| `metadata.labels` | `app.oam.dev/name`, `app.oam.dev/namespace`, `app.oam.dev/component`, `component.oam.dev/cluster`, plus `app.oam.dev/replicaKey` when replicated and `component.oam.dev/control-plane-for: <cluster>` on a `-cp` |
| `metadata.annotations` | `component.oam.dev/dispatched-at` (RFC 3339, UTC, to the second) |
| `spec.apply` | `appkeeper.Policies(app)`: applyOnce, garbageCollect, sharedResource, takeOver, readOnly, resourceUpdate; `adoptFrom: Application/<ns>/<app>` while the Application's trackers still record that component's in-process resources |
| `spec.health` | `context` = `definition.GetBaseContextLabels(wl.Ctx)` (`name`, `appName`, `appRevision`); `workload` and each trait from `FullTemplate.AsStatusRequest(params)`: healthPolicy, customStatus, details, ancestors (the `extends` chain), parameter |
| `spec.resources[].role` | `output` for the workload; `outputs.<name>` for an object labelled `trait.oam.dev/resource: <name>` |
| `spec.resources[].definition` | `{kind: Component, type: <ComponentDefinition>}` for the workload and auxiliary outputs; `{kind: Trait, type: <trait name>}` for a trait's outputs |
| `spec.observe` | one entry per distinct read of this component by any other component (5.7) |
| `spec.postRender` | `postRenderSpec` (5.6) |
| `spec.requester` | `auth.GetUserInfoInAnnotation(app)`; nil when the name is empty |

The payload Secret is `<Component name>-payload`, Opaque, same namespace and labels as the Component, one data key
`payload` holding `gzip+json/v1`. A compressed payload over 900 KiB (`MaxPayloadBytes = 900 * 1024`) fails the dispatch.
`componentdispatch.EncodePayload` returns `ErrPayloadTooLarge` wrapped with the sizes, and
`componentPackage.build` wraps that with the Component's name:

```go
// pkg/componentdispatch/payload.go
ErrPayloadTooLarge = errors.New("component payload is too large")
...
return nil, "", fmt.Errorf("%w: %dKiB compressed, over the %dKiB limit", ErrPayloadTooLarge, buf.Len()/1024, MaxPayloadBytes/1024)

// pkg/controller/core.oam.dev/v1beta1/application/component_dispatch.go, build
return nil, nil, fmt.Errorf("packaging component %s: %w", p.target.name(), err)
```

`<n>` is the compressed size in KiB, rounded down. What the user sees depends on the path:

| Path | Message |
| --- | --- |
| `apply-component` step (`dispatchedDelivery.apply`) | `DispatchComponent: packaging component <Component name>: component payload is too large: <n>KiB compressed, over the 900KiB limit` |
| `deploy` step, one placement | `Found 2 errors. [(error health check from <cluster>/<namespace>/<replicaKey>/<component>: packaging component <Component name>: component payload is too large: <n>KiB compressed, over the 900KiB limit), (error encountered in cluster <cluster>: DispatchComponent: packaging component <Component name>: component payload is too large: <n>KiB compressed, over the 900KiB limit)]` |

The deploy step runs the health check first (`componentDispatched` builds the package too, at revision 0), then the
apply, and joins both errors with `velaerrors.AggregateErrors` (`pkg/workflow/providers/multicluster/deploy.go`). The
workflow engine (kubevela/workflow `pkg/tasks/custom`, `executor.err`) sets the step to phase `Failed`, reason
`Execute`, with the CUE evaluation's error text as its `message`, and retries the step with its backoff. The provider's
error reaches it through the step's CUE evaluation; whether CUE adds a path prefix to that text is not established
from the code here.

No new type is added to the Application. Its status gets one new condition type, `Handover` (5.10).

---

## 4. Flows

### 4.1 What wakes the hub

| Trigger | Effect |
| --- | --- |
| Application events, ResourceTracker events, definition events | As upstream |
| Requeue while the workflow runs and vela-agent has not reported a Component healthy | `requeueOnAgent` (4.4) |
| Update to the signing keys Secret that changes the active key, or removes a key | Every Application with `app.oam.dev/dispatch: component` is enqueued (`watchSigningKeys`, its own single-object cache) |
| `--application-re-sync-period` | As upstream. After the workflow has succeeded, this is how the hub learns of later health changes: nothing watches `Component` |

### 4.2 Choosing the delivery

`h.delivery()` returns `dispatchedDelivery` when the gate is on and the Application's `app.oam.dev/dispatch` annotation is
exactly `component`, else `inProcessDelivery`. `dispatchesComponents()` has one caller. Every difference between the
paths is one method of `componentDelivery`:

```go
// pkg/controller/core.oam.dev/v1beta1/application/component_delivery.go
type componentDelivery interface {
	selectTraits(ctx context.Context, comp common.ApplicationComponent, wl *appfile.Component, af *appfile.Appfile) ([]*appfile.Trait, error)
	readsLiveWorkload() bool
	apply(ctx context.Context, p renderedPlacement) (*unstructured.Unstructured, []*unstructured.Unstructured, bool, string, error)
	health(ctx context.Context, p renderedPlacement) (bool, *common.ApplicationComponentStatus, *unstructured.Unstructured, []*unstructured.Unstructured, error)
	applyPostDispatch(ctx monitorContext.Context, appParser *appfile.Parser, af *appfile.Appfile) error
	prunesOnRefresh() bool
	policyContextCoversMetadata() bool
	placementObjects(ctx context.Context, component, cluster, ns string, counts placementCounts) ([]*unstructured.Unstructured, []*unstructured.Unstructured, error)
	resign(ctx monitorContext.Context, appParser *appfile.Parser, af *appfile.Appfile) error
	handOver(ctx monitorContext.Context, component string, inProcess, dispatched []v1beta1.ManagedResource) handoverStep
}

// renderedPlacement is one component rendered for one placement.
type renderedPlacement struct {
	af         *appfile.Appfile
	wl         *appfile.Component
	manifest   *types.ComponentManifest
	workload   *unstructured.Unstructured
	traits     []*unstructured.Unstructured
	cluster    string
	namespace  string
	replicaKey string
}

// handoverStep is where one component's handover stands: what it waits on, whether it is
// still in progress, whether it is to be dispatched again without adoptFrom, and any error.
type handoverStep struct {
	wait       string
	inProgress bool
	again      bool
	err        error
}

type inProcessDelivery struct{ h *AppHandler }
type dispatchedDelivery struct{ h *AppHandler }
```

`apply` returns the workload, the traits, healthy, a waiting reason (non-empty means "not yet", not an error) and an
error. `health` returns healthy, the service status, and the live workload and trait outputs for the step's outputs.
`selectTraits` returns the traits whose component reads are delivered for this render, and leaves on `wl.Traits` the
traits rendered now. `apply`, `health`, `selectTraits` and `readsLiveWorkload` live in `generator.go`; the rest in
`component_delivery.go`.

| Method | `inProcessDelivery` | `dispatchedDelivery` |
| --- | --- | --- |
| `selectTraits` | Gate `MultiStageComponentApply` off: all traits. On: drops PostDispatch traits from `wl.Traits` unless `postDispatchReady(wl)` (the service's `WorkloadHealthy` or `Healthy`) or another component reads its outputs (`componentOutputsConsumed`); returns `wl.Traits` | Gate off: all traits, `wl.Traits` untouched. On: refuses when another component reads an output (`componentOutputsConsumed`); else `wl.Traits, wl.PostDispatchTraits = splitPostDispatch(wl.Traits)` and returns every trait, since the parameters it ships are resolved now |
| `readsLiveWorkload` | `true` | `false`: no live `context.output` read |
| `apply` | `contextWithAdoptFrom(ctx, h.dispatchedFrom(wl.Name))`; gate on: `generateDispatcher` and run each stage; gate off: `h.Dispatch` workload and traits, then `collectHealthStatus`; then, unless `DisableResourceApplyDoubleCheck`, `getComponentResources` reads the live objects back as the requester | `h.dispatchComponent(...)`; an error is wrapped `DispatchComponent`; returns the rendered workload and traits, healthy, and the late message as the waiting reason |
| `health` | `ContainsResources(workload + traits)`, false if not; then `collectHealthStatus` as the requester | `componentDispatched(...)`, false if not; then `componentHealthCheck(...)`; no live outputs |
| `applyPostDispatch` | `h.applyPostDispatchTraits(ctx, appParser, af)` | `nil`: vela-agent renders them |
| `prunesOnRefresh` | `true` | `false`: vela-agent collects what a new revision no longer carries |
| `policyContextCoversMetadata` | `false` | `true`: what vela-agent applied changes only through the next signed revision |
| `placementObjects` | `h.componentObjects(ctx, component, cluster, ns, counts, controlPlaneOnlyTraits(h.currentAppRev))` (live reads) | `h.observedObjects(ctx, component, cluster, ns, counts)` (from `Component.status`) |
| `resign` | `nil` | `h.resignComponents(ctx, appParser, af)` |
| `handOver` | Nothing when no Component is recorded. Else, if not `healthyEverywhere(component)`, waits; else deletes the payload records, then the Component records, through `resourceKeeper.Delete`, ignoring `ErrDeletePending`; always `inProgress` | `h.handOver(ctx, component, inProcess, dispatched)` (4.9), its error wrapped `handing component %s to its Components`; `inProgress` while in-process records remain or `again` |

### 4.3 Dispatching one placement

`applyComponentFunc` renders exactly as upstream (`prepareWorkloadAndManifests`, `renderComponentsAndTraits`), then calls
`delivery().apply`. For a dispatched Application that is `dispatchComponent`:

```mermaid
sequenceDiagram
  participant W as deploy / apply-component step
  participant H as hub (dispatchComponent)
  participant K as resource keeper
  participant C as target cluster
  W->>H: rendered workload + traits, cluster, namespace, replica
  H->>H: renderedComponent (policies, adoptFrom, health, postRender)
  H->>H: admitRendered: CheckAdmission on each carried object
  H->>H: readsOfProducer, packages() (main, maybe -cp)
  loop each package
    H->>C: liveComponent: Get as the hub, trustStatus, label check
    H->>H: build at live revision, SameSpec? keep : revision+1, sign
    H->>K: Dispatch payload Secret (as the hub)
    K->>C: apply Secret, record in the Application's tracker
    H->>K: Dispatch Component (as the hub)
    K->>C: apply Component, record in the Application's tracker
  end
  H->>W: healthy?, late message (reportComponentHealth)
```

Order inside one placement:

1. `renderedComponent`: target, Terraform flag, `spec.apply` from the Application's policies, `adoptFrom` if
   `appliedInProcess(component)`, workload health unless `SkipApplyWorkload`, `postRenderSpec`, trait health for
   `wl.Traits` and `wl.PostDispatchTraits`.
2. `admitRendered`: label each object with the cluster it is applied to (a control-plane-only trait's objects on a remote
   placement get `local`) and run `resourcekeeper.CheckAdmission(ctx, app.Namespace, objs)`. A refusal returns
   `component <name>: <reason>`; nothing is signed or written.
3. `readsOfProducer`: every read other components make of this one (only when CEL expressions are enabled for the
   Application).
4. `packages()`: one package for a hub placement; for a remote placement, control-plane-only trait objects and their trait
   health move to a second package for the hub (`-cp`), made only when it holds something.
5. For each package, `deliver`:
   - read the live Component (once per reconcile, 4.6);
   - build at the live revision (1 when there is none), set `spec.requester`;
   - `SameSpec(live, built)`: same, keep the revision and the live `dispatched-at`; different, `revision+1` and
     `dispatched-at` = now;
   - sign with the active key;
   - note the payload in `h.writing`, then two separate `h.Dispatch` calls, Secret first, Component second
     (`Dispatch` applies a batch in parallel, so one call would not order them);
   - remember what was written as this reconcile's copy, with the live status carried over.
6. `reportComponentHealth` builds the service status (4.4) and returns the late message, which `applyComponentFunc`
   returns as its waiting reason, so the deploy step shows it.

An error at any point is wrapped `DispatchComponent: ...` and fails the step attempt; the workflow retries it with its
backoff.

### 4.4 Health, status and pacing

`componentHealthCheck` (the deploy step's health check and `evalStatus` after success) first requires
`componentDispatched`: the current revision's tracker must already record the Components and payload Secrets this render
would write (built at revision 0 and compared by identity through `ContainsResources`). Only then does it read the live
Components and report. So a spec change is never reported healthy on the strength of the previous revision, and a
change that cuts no ApplicationRevision (an annotation edit) dispatches nothing.

`reportComponentHealth` walks the main Component then the `-cp`:

| Situation | Service status |
| --- | --- |
| `observedRevision == revision` | vela-agent's `status.health`; `WorkloadHealthy` and `Details` come from the main Component only; traits from both; healthy only if both are |
| Ready condition on the current generation is False with a reason other than `WorkloadUnhealthy` / `TraitUnhealthy` | unhealthy, message `vela-agent on cluster <c>: <reason>: <message>` |
| not yet observed | unhealthy, `waiting for vela-agent on cluster <c> to apply revision <n> of Component <ns>/<name>`; `WorkloadHealthy` stays at vela-agent's last report |
| no Component at all (health check only) | `Component <ns>/<name> has not been dispatched to cluster <c>` |
| not applied within `--component-reconciler-timeout` of `dispatched-at` | the late message (5.9), plus a `ComponentNotApplied` Warning event |

The status names the cluster as the placement did (`""` for the hub's default placement, as in-process), since services
are matched by cluster.

If any Component is unhealthy, the handler sets `waitingOnAgent` and records each waited-on Component (cluster, key,
revision, status). Then, on the running-workflow path only:

```mermaid
flowchart LR
  R[render, workflow running] -->|waitingOnAgent| N{"next = max(backoff, render interval)"}
  N -->|next <= render interval| S[store agentWait, requeue after health interval]
  N -->|next > render interval| B[forget wait, requeue after backoff]
  S --> Q[reconcile: waitOnlyOnAgent]
  Q -->|same uid, generation, annotations, not deleting, not lapsed, each Component same revision and status| S2[requeue after health interval, no render]
  Q -->|anything changed| R
```

The wait is kept per Application in `Reconciler.agentWaits` (a `sync.Map` keyed by the Application's
`client.ObjectKey`). `Setup` creates the map, with `ClusterReader`, only when `Args.ComponentKeysNamespace` is set (gate
on); with no map, both functions do nothing. `Reconcile` calls `waitOnlyOnAgent` right after the controller-requirement
check and, when it returns true, returns `RequeueAfter: agentHealthInterval()` with no render.

```go
// pkg/controller/core.oam.dev/v1beta1/application/component_agent_wait.go
type agentWait struct {
	uid         types.UID
	generation  int64
	annotations map[string]string
	until       time.Time
	components  []waitedComponent
}

type waitedComponent struct {
	cluster  string
	key      client.ObjectKey
	revision int64
	status   v1alpha1.ComponentStatus
}

func (r *Reconciler) requeueOnAgent(app *v1beta1.Application, h *AppHandler, backoff time.Duration) time.Duration
func (r *Reconciler) waitOnlyOnAgent(ctx context.Context, app *v1beta1.Application) bool
```

`requeueOnAgent` stores the Application's UID, generation, a copy of its annotations, `until = now + next` (`next` is
`h.workflowRequeue(backoff)`), and `h.waitedOn`. The wait has lapsed once `time.Now()` is no longer before `until`.
So a stored wait lives at most one render interval. `waitOnlyOnAgent` forgets the wait and renders when the UID,
generation or annotations differ, the Application is being deleted, the wait has lapsed, or `ClusterReader` is nil.
Otherwise it reads each waited-on Component through `ClusterReader` on its cluster; a read error, another
`spec.revision`, or a status that is not `equality.Semantic.DeepEqual` forgets the wait and renders. A label-only edit
to the Application moves none of these, so it renders when the wait lapses.

So a waiting Application renders at most every `--component-agent-render-interval` (5s), reads only its Components
every `--component-agent-health-interval` (1s) in between, and renders as soon as one changes. Once the workflow backoff
passes the render interval, the backoff alone paces it, so a cluster whose vela-agent is down is not read every second.
`waitOnlyOnAgent` compares the raw status; any change renders, and the render applies `trustStatus`.

### 4.5 Deleting a Component: tombstone first

The keeper's `BeforeDelete` is `tombstoneFirst` whenever the hub has signing keys, for every Application (an annotated one
or not), so a Component left after the annotation is removed still goes through a tombstone.

```mermaid
sequenceDiagram
  participant G as keeper (GC, Delete, StateKeep)
  participant H as tombstoneFirst
  participant C as cluster
  participant A as vela-agent
  G->>H: about to delete Component X
  H->>H: ownObject(X)? (labelled as this app, signed by the hub)
  alt not the hub's
    H-->>G: ready (bare delete, as the requester)
  else the hub's
    H->>C: Get X as the hub, trustStatus
    alt spec.delete and observedRevision >= revision
      H-->>G: ready, delete
    else no tombstone yet
      H->>C: Update X: {target, revision+1, delete: true, apply, requester}, signed
      H-->>G: pending (ErrDeletePending), record wait
    end
  end
  A->>C: collect, then set observedRevision
```

```go
// tombstoneFirst, component_dispatch_handler.go
live.Spec = v1alpha1.ComponentSpec{
	Target:    live.Spec.Target,
	Revision:  live.Spec.Revision + 1,
	Delete:    true,
	Apply:     live.Spec.Apply,
	Requester: live.Spec.Requester,
}
```

The tombstone's spec is exactly those five fields: `target`, `revision + 1`, `delete: true`, `apply` (the GC policy
still matters) and `requester` (vela-agent collects as the identity it applied as). `resources`, `health`, `postRender`,
`observe` and `payload` are dropped. It is then signed with the active key (a new `signature`) and written with
`h.Client.Update` as the hub. Only the spec is replaced: the live labels and `dispatched-at` annotation stay. A
Component that already has `spec.delete` is not written again; the hook only records the wait. A held delete leaves the tracker's finalizer, so GC reports
unfinished and runs again. The waits go to the Application's `Deleting` condition (`Ready=False`, reason `Deleting`)
with the first wait as its message, and a `WaitingForTombstone` Normal event. It waits for as long as it takes. An
operator who gives up on a cluster deletes the Component by hand, which vela-agent treats as leaving the resources in
place.

The same path covers a component removed from the Application, a cluster leaving the topology (the outdated tracker's
records), and the Application being deleted. Payload Secrets have no hook and are deleted directly.

### 4.6 Reads of Components

Every read of a Component, its status or the signing keys is made as the hub (`asHub` clears the requester from the
context) through `h.reader()`: the reconciler's `ClusterReader` (`multicluster.NewClusterReader`, uncached, routed to
the cluster the context names), else the API reader, else the client. Each Component is read once per reconcile
(`h.live`, keyed `cluster/namespace/name`); what the reconcile writes replaces the kept copy. The key ring is read once
per reconcile. A live Component whose labels name another Application, component or cluster is refused:
`component <ns>/<name> on cluster <c> belongs to something else (<label>="<got>", not "<want>")`.

`trustStatus` runs at all four places a Component's status is read: `liveComponent`, `liveComponents`, `observedObjects`
and `tombstoneFirst`. For a cluster other than `local` it reads the cluster's credential Secret on the hub
(`<ClusterGatewaySecretNamespace>/<cluster>`) once per reconcile. If the Secret is labelled
`cluster.core.oam.dev/dispatch-only: "true"`, the key in its `cluster.core.oam.dev/agent-status-key` annotation must
verify the status (`componentdispatch.VerifyStatus`); if it does not, or the key cannot be read, the status is emptied
and an `UnverifiedComponentStatus` Warning event says
`ignoring the status of Component <ns>/<name> on cluster <c>: <error>`. An empty status reads as not yet applied, so the
hub waits rather than acting on a forgery; that includes a tombstone's `observedRevision`. Clusters joined otherwise, and
the hub itself, are trusted as before.

### 4.7 Writing as the hub, applying as the requester

The keeper normally reads, applies and deletes as the Application's requester. The hub's hooks make it act as itself
for its own objects:

| Hook | Says the object is the hub's when |
| --- | --- |
| `OwnObject` (manifest being applied, or live object being deleted) | labelled `app.oam.dev/name` and `app.oam.dev/namespace` as this Application, and a `Component` whose spec verifies against one of the hub's keys; or a Secret named `<x>-payload` that this reconcile is writing, or whose Component `<x>` on that cluster is this Application's, names it in `spec.payload.secretRef`, and is hub-signed |
| `OwnRecord` (tracked record, before its object is read) | a `core.oam.dev/v1alpha1` `Component`, or a `v1` Secret named `*-payload`; `OwnObject` decides once it is read |

A suffix or kind alone is never trusted for a write: an Application's own workflow can write a Secret named `x-payload`,
but cannot forge the hub's signature. What a Component carries is applied on the spoke as `spec.requester` by vela-agent
(KEP-2.2), so the requester needs no access to Components, and the target cluster's RBAC bounds the payload.

### 4.8 Component reads (`$(component.x)`)

For a dispatched producer, `placementObjects` is `observedObjects`: list the producer's Components on the placement
cluster and namespace (labels app, app namespace, component, `component.oam.dev/cluster`), plus its `-cp` on the hub
when the producer has exactly one placement in that cluster. Each must have `observedRevision == revision`, or the read
waits with `ComponentReadNotReady` and the reason
`waiting for vela-agent on cluster <c> to observe revision <n> of Component <ns>/<name>`. A Component at revision 0
waits the same way.

`ComponentReadNotReady` is upstream's type, unchanged; this branch adds `observedObjects` as one more place that
returns it:

```go
// pkg/sources/source_component_reads.go
type ComponentReadNotReady struct{ Reason string }

func (e ComponentReadNotReady) Error() string { return e.Reason }

// Is makes a ComponentReadNotReady match celengine.ErrNotReady.
func (e ComponentReadNotReady) Is(target error) bool { return target == celengine.ErrNotReady }

func IsComponentReadNotReady(err error) bool {
	return errors.Is(err, celengine.ErrNotReady)
}
```

It is a wait, not a failure. `prepareWorkloadAndManifests` returns it unwrapped from `componentReads().deliver`, and
each caller turns it into a wait:

| Caller (`application/`) | Where the reason surfaces |
| --- | --- |
| `applyComponentFunc` (`generator.go`) | `h.recordWaiting`: the component's service at that cluster and namespace goes `Healthy: false` with `Message` = the reason. The reason is returned as the apply's waiting string, so the deploy step reads `<cluster>/<namespace>/<replicaKey>/<component> is <reason>` and waits, with no error |
| `checkComponentHealth` (`generator.go`) | An unhealthy service status with `Message` = the reason; no error |
| `renderComponentFunc` (`generator.go`) | An error: `component "<name>" cannot be rendered until what it reads is ready: <reason>` |
| `applyPostDispatchTraits` (`apply.go`, in-process only) | `h.recordWaiting`; that component's PostDispatch traits are held back this reconcile |

Each resource is rebuilt from
its `spec.resources` identity, with every observed value set at the fields its name lists (parents first, so a field
read on its own wins over the copy inside a parent read whole). Sealed values are opened with the hub key named in
`status.sealedWith`. Outputs get `trait.oam.dev/resource: <name>`; workloads get the Component's replica key.

### 4.9 Handover

A change of dispatch mode is a new ApplicationRevision (5.4), so the workflow runs again in the new mode. Trackers
follow the Application's generation (`<app>-v<gen>`), which an annotation does not move, so both owners' records can
sit in one tracker; `completeHandover` finishes the move explicitly, before every state keep (succeeded and suspended
paths, unless failed after retry).

```mermaid
stateDiagram-v2
  direction LR
  state "To Components" as F {
    [*] --> Adopting: dispatched with adoptFrom
    Adopting --> Forgetting: vela-agent applied the adoptFrom revision
    Forgetting --> Collecting: ForgetTakenOver dropped records the Components control
    Collecting --> Redispatch: leftovers no Component carries deleted
    Redispatch --> [*]: dispatched again without adoptFrom
  }
  state "Back to the Application" as B {
    [*] --> AppliedInProcess: in-process apply adopts from Component/<ns>/<name>
    AppliedInProcess --> Retiring: healthy everywhere
    Retiring --> [*]: payloads deleted, Components tombstoned and collected
  }
```

| Direction | Per component, before each state keep |
| --- | --- |
| To Components (`dispatchedDelivery.handOver`) | `ForgetTakenOver` the in-process records whose live object another owner now controls. If records remain: wait until every Component has applied a revision carrying `adoptFrom` (`adoptionApplied`), then delete through the keeper each remaining record no Component carries (`carrier`), and report each carried one not yet adopted. Once none remain and any Component still carries `adoptFrom`, dispatch again at each placement read from the live Components (replica keys included), now without `adoptFrom` |
| Back (`inProcessDelivery.handOver`) | The in-process apply and PostDispatch apply adopt from `Component/<ns>/<name>` of every Component the trackers record (`dispatchedFrom`). Once the component is placed and healthy everywhere, delete its payload records first, then its Component records through `keeper.Delete`, which runs the tombstone |

The pieces, with their signatures:

```go
// pkg/resourcekeeper/resourcekeeper.go (ResourceKeeper interface)
TrackedComponentResources(component string) []v1beta1.ManagedResource
ForgetTakenOver(context.Context, []v1beta1.ManagedResource) ([]v1beta1.ManagedResource, error)

// pkg/resourcekeeper/containsresources.go
func (h *resourceKeeper) TrackedComponentResources(component string) []v1beta1.ManagedResource
func (h *resourceKeeper) ForgetTakenOver(ctx context.Context, mrs []v1beta1.ManagedResource) ([]v1beta1.ManagedResource, error)

// pkg/controller/core.oam.dev/v1beta1/application/component_dispatch_handler.go
func (h *AppHandler) completeHandover(ctx monitorContext.Context, appParser *appfile.Parser, af *appfile.Appfile) (bool, []string, error)
func (h *AppHandler) handOver(ctx context.Context, component string, inProcess, dispatched []v1beta1.ManagedResource) (string, bool, error)
func splitTracked(tracked []v1beta1.ManagedResource) (inProcess, dispatched []v1beta1.ManagedResource)
func (h *AppHandler) liveComponents(ctx context.Context, dispatched []v1beta1.ManagedResource) ([]*v1alpha1.Component, error)
func adoptionApplied(comps []*v1alpha1.Component) bool
func carrier(mr v1beta1.ManagedResource, comps []*v1alpha1.Component) *v1alpha1.Component
func (h *AppHandler) healthyEverywhere(component string) bool
func (h *AppHandler) dispatchedFrom(component string) []string
func contextWithAdoptFrom(ctx context.Context, keys []string) context.Context
func adoptFromContext(ctx context.Context) []apply.ApplyOption
```

| Function | What it does |
| --- | --- |
| `TrackedComponentResources` | Under the keeper's lock, every record not marked `Deleted` whose `Component` is `component`, from the current, root and every history tracker; `Data` is cleared on the copies |
| `splitTracked` | `dispatched` = `core.oam.dev/v1alpha1` `Component` records, plus a Secret record named `<recorded Component name>-payload` on the same cluster and namespace; `inProcess` = the rest |
| `ForgetTakenOver` | For each record, `Get` the live object as the keeper itself (`asSelf`, no requester) on the record's cluster. NotFound is kept (skipped). Any other read error fails. A record is taken over when `!IsResourceManaged(obj, h.owner)`. Each taken record is removed from every tracker that holds it (`resourcetracker.DeletedManifestInResourceTracker(..., true)`), the resource untouched. Returns the removed records |
| `liveComponents` | Reads each recorded Component as the hub on its cluster, skips NotFound, runs `trustStatus` |
| `adoptionApplied` | True when there is at least one live Component and every one has `spec.apply.adoptFrom` set, `spec.revision != 0`, and `status.observedRevision == spec.revision` |
| `carrier` | The first live Component on the same cluster (`normaliseCluster`) whose `spec.resources` has an entry with the record's apiVersion, kind, namespace and name. For a trait's record (`mr.Trait != ""`) and a Component with `spec.postRender`: once `observedRevision == revision` and `PostRendered` is True, only a match in `status.resources` carries it; before that, any `spec.postRender.traits[].type` equal to `mr.Trait` does |
| `healthyEverywhere` | At least one service for the component, and every one `Healthy` |
| `dispatchedFrom` | `Component/<ns>/<name>` for every Component record the trackers hold for the component |
| `contextWithAdoptFrom` / `adoptFromContext` | Carry those keys on the context; `h.Dispatch` turns them into `apply.AdoptFrom(keys...)` |

The exact test for "another owner now controls" the live object, from `pkg/resourcekeeper/cache.go`:

```go
func IsResourceManaged(manifest *unstructured.Unstructured, owner resourcetracker.Tracked) bool {
	if owner.ControlledBy(manifest) == owner.Key() || (manifest.GetResourceVersion() == "" && !owner.Orphaning()) {
		return true
	}
	annotations := manifest.GetAnnotations()
	if annotations == nil || annotations[oam.AnnotationAppSharedBy] == "" {
		return false
	}
	return apply.ContainsSharer(annotations[oam.AnnotationAppSharedBy], owner.Key())
}
```

So a record is forgotten when the live object's controller key (from its `owner.oam.dev/*` labels, or for an
Application its `app.oam.dev/name` and `app.oam.dev/namespace` labels, `appkeeper` `applicationTracked.ControlledBy`)
is not the Application's key, and the Application is not listed in `app.oam.dev/shared-by`. An object read from the
API server always has a resource version, so the second clause does not apply. An object that names no controller at
all also reads as not managed, and its record is forgotten too.

`handOver` (dispatched side), in order:

1. `liveComponents(dispatched)`.
2. If `inProcess` is non-empty: `ForgetTakenOver(inProcess)`; the records it did not remove are `remaining`.
3. If `remaining` is non-empty and not `adoptionApplied(comps)`: wait `component %s: waiting for vela-agent to adopt its resources`.
4. Else for each remaining record: if `carrier` finds a Component, list it as not yet adopted; if none, `resourceKeeper.Delete` it (a resource the component no longer renders). Any carried: wait `component %s: waiting for vela-agent to adopt %s`.
5. If any live Component still has `spec.apply.adoptFrom`: return `again`, and `completeHandover` dispatches the component again at each placement from `dispatchedPlacements` (live Components, replica keys included).

`handoverAndStateKeep` then re-signs (4.10), runs the state keep, and sets the `Handover` condition (5.10).

### 4.10 Re-signing on a key change

`resignComponents` runs before every state keep for a dispatched Application. For each component, if any live,
non-tombstone Component carries `spec.signature.keyID` other than the active key, it is dispatched again at each of its
placements. The spec is unchanged, so `SameSpec` keeps the revision and `dispatched-at`; only the signature changes.
Ed25519 is deterministic, so an unchanged spec under the same key signs identically and writes nothing. The key watch
(4.1) makes this run straight after a rotation or revocation, not at the next resync.

### 4.11 Out-of-workflow refreshes

`reapplyComponents` (source and policy-context refresh) re-applies components; for a dispatched Application it does not
prune, since the Application tracks the Component and payload Secret, not the resources (`prunesOnRefresh` false). For a
policy with `apply-data-changes`, the policy's labels and annotations are hashed with its context
(`policyContextHashes(results, true)`), so a metadata change re-dispatches through the same refresh, as a context change
does. In-process Applications keep relabelling the tracker's recorded manifests.

### 4.12 Listing resources

`componentdispatch.ExpandComponents(ctx, cli, mrs)` replaces each `Component` record with the entries of its
`status.resources` (same cluster, component, trait from `definition`), drops its payload Secret record, drops a Component
that is gone, and keeps one it cannot read as itself. `vela status --tree` and both VelaQL collectors
(`ListApplicationResources`, `FindResourceFromResourceTrackerSpec`, current and legacy) call it, so VelaUX's resource
views (VelaQL in process) show what vela-agent applied. prism's `ApplicationResourceTracker` is unchanged and still shows
the Component.

### 4.13 Failure, restart and races

| Case | Behaviour |
| --- | --- |
| Hub restarts | Nothing in memory matters: revision and `dispatched-at` come from the live Component, the agent wait map is rebuilt on the next render |
| vela-agent down or missing | The Application waits and says so by cluster after the timeout; an agent that comes back carries on with no manual step |
| Cluster unreachable on delete | The tombstone waits for ever, named in `Deleting` and `WaitingForTombstone` |
| Payload Secret seen under the previous spec | vela-agent fails the digest check and retries (KEP-2.2); the hub always writes the Secret first |
| Two placements whose names would read the same | The hash in the name keeps them apart (5.1) |
| A Component written by something else under our name | Refused by the label check before any write |
| Gate on, no signing keys | `component dispatch is on, but the controller has no component signing keys` |
| Gate off, annotation still on | Delivered in-process; it hands back, and with no signing keys the Components are deleted without a tombstone, which vela-agent treats as leaving their resources |

---

## 5. Settings and the code that carries them

### 5.1 Names

```go
// pkg/controller/core.oam.dev/v1beta1/application/component_dispatch.go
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
		suffix = controlPlaneSuffix // "-cp"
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
```

| Component | Name | Where |
| --- | --- | --- |
| Main | `<app>-<component>[-<replica>]-<cluster>-<8 hex>`, e.g. `shop-web-prod-use1-1a2b3c4d` | target cluster, placement namespace |
| Hub control plane | `<app>-<component>[-<replica>]-<cluster>-<namespace>-<8 hex>-cp` | `local`, the Application's namespace; `component.oam.dev/cluster: local`, `component.oam.dev/control-plane-for: <cluster>` |
| Payload | `<Component name>-payload` | beside its Component |

A `-cp` Component is made only for a placement on a cluster other than `local`, and only when there is a control-plane-only
trait object or trait health for it. On `local`, control-plane-only objects ride in the main Component.

### 5.2 Opt-in, gate and flags

| Setting | Default | Meaning |
| --- | --- | --- |
| Feature gate `EnableComponentDispatch` | false (Alpha) | Runs vela-agent for the hub's own cluster, the trust push, and lets Applications opt in. Chart: `featureGates.enableComponentDispatch` |
| Annotation `app.oam.dev/dispatch: component` | absent | This Application's components are dispatched. Any other value is in-process delivery |
| `--component-reconciler-timeout` | 2m | How long a dispatched Component may wait for vela-agent to apply its revision before its Application reports, by cluster, that nothing is applying it. The Application keeps waiting |
| `--component-agent-render-interval` | 5s | The least time between renders of an Application that waits on vela-agent to report a dispatched Component healthy. The workflow's backoff applies above it |
| `--component-agent-health-interval` | 1s | How often an Application that waits on vela-agent reads its dispatched Components between renders, rendering again as soon as one changes |

The three durations reach the reconciler only with the gate on (`Args.ComponentKeysNamespace` is set to the controller
namespace only then, and `Setup` copies them only when it is set). Zero falls back to the defaults above. vela-agent's
own flags (`--agent-only`, `--agent-cluster-name`, `--component-producers`, `--component-signing-key-max-age`) and the
chart's `agent.*` and `componentDispatch.signingKeyMaxAge` are KEP-2.2 and 2.5's.

### 5.3 Revision and `dispatched-at`

```go
// deliver, component_dispatch_handler.go
revision := int64(1)
if live != nil {
	revision = live.Spec.Revision
}
comp, secret, err := p.build(revision)
comp.Spec.Requester = h.requester()
written := time.Now().UTC().Truncate(time.Second)
if live != nil {
	same, err := componentdispatch.SameSpec(live, comp) // canonical JSON of spec without signature
	if !same {
		comp.Spec.Revision++
	} else if at := dispatchedAt(live); !at.IsZero() {
		written = at
	}
}
metav1.SetMetaDataAnnotation(&comp.ObjectMeta, oam.AnnotationDispatchedAt, written.Format(time.RFC3339))
```

The revision is per Component, not the Application's generation or revision. It is persisted only in the Component's
spec. The same revision is signed again when the spec is unchanged: on every render that produces it, and on a key
change. `dispatched-at` sits outside the signature (it is metadata).

`appRevision` is in `spec.health.context`, so any new ApplicationRevision gives every Component a new revision.

### 5.4 Dispatch mode in the revision hash

```go
// revision.go
func withDispatchMode(hash, mode string) (string, error) {
	if mode == "" {
		return hash, nil // an in-process Application's hash is unchanged
	}
	return utils.ComputeSpecHash(struct{ Hash, Dispatch string }{hash, mode})
}
```

`currentAppRevIsNew` also treats a differing `app.oam.dev/dispatch` between the Application and the latest (or a
matching older) revision as a new revision.

### 5.5 Admission before signing

`admitRendered` reuses master's `resourcekeeper.CheckAdmission(ctx, ownerNamespace, manifests)`: the
`NamespaceAdmissionHandler` (`--allow-cross-namespace-resource`), the `ResourceTypeAdmissionHandler`
(`--allow-resource-types`), then the installed check, which the Application controller sets to
`scopeconfine.Default.Check` (definition confinement: never `vela-system`, cluster-scoped kinds only where granted). It
runs on the workload and every trait object, each labelled with the cluster it is applied to, before packaging, in both
`dispatchComponent` and `componentDispatched`. The chain may change the objects (the cluster label), so running it in
both keeps the payload, and so the tracker check, the same.

### 5.6 PostDispatch traits

`selectTraits` moves PostDispatch traits (`TraitDefinition.spec.stage: PostDispatch`) into `wl.PostDispatchTraits`
when `MultiStageComponentApply` is on.

With `MultiStageComponentApply` off, `dispatchedDelivery.selectTraits` returns every trait and leaves `wl.Traits`
whole, so `wl.PostDispatchTraits` is empty. The hub then renders PostDispatch traits with the workload, as ordinary
traits, and they ride in the payload. `postRenderSpec` returns nil (no `spec.postRender`), none of the refusals below
run (including the outputs-read one), and the render has no live `context.output` (`readsLiveWorkload` is false, and the
live read in `prepareWorkloadAndManifests` is gated on `MultiStageComponentApply` anyway). This matches upstream with
the gate off, where in-process traits are not staged either.

`postRenderSpec` builds:

| `spec.postRender` field | From |
| --- | --- |
| `context` | the component's base context file, decoded; the keys `output`, `outputs` and `traitType` (`velaprocess.ContextTraitType`, `pkg/cue/process/keyword.go`) are deleted, since vela-agent fills those |
| `namespace` | the placement's override namespace |
| `traits[].type` | the trait type label |
| `traits[].templates` | the trait's template, then each ancestor in the `extends` chain, by name |
| `traits[].parameter` | parameters with `$(source.x)` and `$(component.x)` resolved (`sources.ResolveSourceExpressions`) |
| `traits[].labels`, `annotations` | `traitContract` (below) |
| `traits[].filterAnnotationKeys` | `appfile.FilteredAnnotationKeys(af.AppAnnotations)`, so the hub's list decides |

`traitContract` stamps a stand-in output (`v1` `ConfigMap` named `stand-in`, labelled `trait.oam.dev/type: <type>`)
beside a copy of the workload, runs `af.SetOAMContract` and `assemble.PrepareBeforeApply` on it, then deletes
`trait.oam.dev/type` (left to vela-agent) and `app.oam.dev/cluster` (`dropClusterLabel`, as for payload objects). What
survives:

| Kind | Keys |
| --- | --- |
| Labels | `app.oam.dev/name`, `app.oam.dev/namespace`, `app.oam.dev/appRevision`, `app.oam.dev/component` (`generateAndFilterCommonLabels`); every Application label, less `app.oam.dev/cluster` and the keys in `filter.oam.dev/label-keys`; `app.oam.dev/resourceType: TRAIT`; `app.oam.dev/app-revision-hash`; `app.oam.dev/revision` (the component revision) unless `DisableAllComponentRevision`; `trait.oam.dev/manage-workload: "true"` when the TraitDefinition sets `manageWorkload` |
| Annotations | the Application's annotations (`af.AppAnnotations`, through `util.InheritAnnotations`), less the keys in `filter.oam.dev/annotation-keys`; an inherited `app.oam.dev/last-applied-configuration` opt-out is dropped |

The refusals, in the order the code checks them. The first two rows carry their own `component <c>: ` prefix
(`selectTraits` during the render, `postRenderSpec` at dispatch); the rest come from `postRenderTrait`, wrapped
`component <c>, trait <t>: ` (`<t>` is the trait's name). Those from `postRenderSpec` and `postRenderTrait` reach the
step as `DispatchComponent: ...`:

| Check | Message |
| --- | --- |
| `selectTraits`: `componentOutputsConsumed` | `component %s: another component reads an output of its PostDispatch traits, which a dispatched component cannot offer yet` |
| workload is nil (`SkipApplyWorkload`) | `component %s: its PostDispatch traits render against its workload, which it does not apply` |
| `ControlPlaneOnly` | `a PostDispatch trait that is controlPlaneOnly cannot be dispatched: vela-agent on the hub has no live workload to render it against` |
| `PodDisruptive` | `a PostDispatch trait that is podDisruptive cannot be dispatched: it changes the workload, which vela-agent renders it after` |
| `WorkloadRefPath != ""` | `a PostDispatch trait with a workloadRefPath cannot be dispatched yet` |
| `wl.Patch` has a `traits` path | `a policy patches this component's trait outputs, which vela-agent renders its PostDispatch traits without` |
| `CheckPostRenderable`: a non-standard import | `<template name> imports "<path>": vela-agent renders PostDispatch traits with the CUE standard library only` |
| `CheckPostRenderable`: `processing` | `<template name> uses processing: vela-agent does not make calls for a PostDispatch trait` |

`CheckPostRenderable` (`pkg/componentdispatch/postrender.go`) can also fail with `parsing <name>: <err>` or
`<name>: import <path>: <err>`, and the context decode with `component <c>: reading the render context: <err>`. All run
only with `MultiStageComponentApply` on.

The PostDispatch traits ship in the first revision, beside the workload; vela-agent renders them once the workload is
healthy. Their trait health is in `spec.health.traits` too. The hub's `applyPostDispatch` is a no-op for a dispatched
Application.

### 5.7 Observations

```go
// observedRead, component_dispatch.go: the role a read names, and its fields up to the first
// list index or field JSONPath cannot spell; that parent is observed whole.
for i, f := range fields {
	if f == "" || strings.ContainsAny(f, "[]{}\\ ") || isIndex(f) {
		return role, fields[:i], true
	}
}
```

| Observation field | Value |
| --- | --- |
| `resource` | the role: `output` or `outputs.<name>` |
| `name` | the fields as a JSON list, e.g. `["status","readyReplicas"]`; `[]` for the whole resource |
| `path` | the fields as JSONPath, dots in a field escaped: `.metadata.annotations.a\.b` |
| `sensitive` | true when the role's resource kind is `Secret` |

Only reads of roles the package carries are added; entries are de-duplicated and sorted by resource then name.
Workflow-step expressions cannot read `component`, so they add nothing.

### 5.8 Labels, annotations, conditions and events

| Kind | Name | Values |
| --- | --- | --- |
| Annotation on Application | `app.oam.dev/dispatch` | `component` |
| Label on Component and payload | `component.oam.dev/cluster` | target cluster (`local` for a `-cp`) |
| Label on Component and payload | `component.oam.dev/control-plane-for` | the placement cluster a `-cp` serves |
| Label on Component and payload | `app.oam.dev/name`, `app.oam.dev/namespace`, `app.oam.dev/component`, `app.oam.dev/replicaKey` | as named |
| Annotation on Component | `component.oam.dev/dispatched-at` | RFC 3339, UTC, seconds, e.g. `2026-12-31T10:15:02Z` |
| Label on cluster Secret (read) | `cluster.core.oam.dev/dispatch-only` | `"true"` |
| Annotation on cluster Secret (read) | `cluster.core.oam.dev/agent-status-key` | vela-agent's status public key |
| Secret (read) | `vela-component-signing-keys` in the controller namespace | the hub's keys (KEP-2.5) |
| Condition on Application | `Handover` | `False`/`InProgress` with the waits joined by `; ` (default `moving resources to their new owner`); `True`/`Complete`, set only once a handover has begun |
| Condition on Application | `Ready` reason `Deleting` | message = first tombstone wait |
| Event | `ComponentNotApplied` (Warning) | the late message |
| Event | `UnverifiedComponentStatus` (Warning) | `ignoring the status of Component <ns>/<name> on cluster <c>: <err>` |
| Event | `WaitingForTombstone` (Normal) | first tombstone wait |
| Event | `FailedGC` (Warning) | a handover error; log `Failed to complete a change of dispatch mode` |
| Event | `FailedApply` (Warning) | a re-sign error; log `Failed to sign Components with the active key` |

No finalizer, webhook or RBAC is added on the hub for this part. The hub reads the cluster credential Secrets and writes
Components and Secrets on each cluster with vela-core's own identity, which the chart already grants.

### 5.9 Messages

Service and step messages:

| When | Message |
| --- | --- |
| Not yet applied | `waiting for vela-agent on cluster %s to apply revision %d of Component %s/%s` |
| Never dispatched | `Component %s/%s has not been dispatched to cluster %s` |
| Late, never applied | `waiting since %s for anything on cluster %s to reconcile Component %s/%s: is vela-agent running there?` |
| Late, behind | `waiting since %s for vela-agent on cluster %s to apply revision %d of Component %s/%s (last applied %d)` |
| vela-agent refused or could not render | `vela-agent on cluster %s: %s[: %s]` (Ready reason, then message) |
| Read waiting | `waiting for vela-agent on cluster %s to observe revision %d of Component %s/%s` |

The time in the late messages is `dispatched-at`, so the message stays the same until something changes and its events
aggregate. The deploy step prints a waiting component as `<placement> is <reason>`, which is why each reads as a wait.

Handover and deletion:

| When | Message |
| --- | --- |
| Forward, nothing adopted yet | `component %s: waiting for vela-agent to adopt its resources` |
| Forward, some not adopted | `component %s: waiting for vela-agent to adopt %s` (each `<Kind> <ns>/<name> (Component <ns>/<name>)`, comma-joined) |
| Back, not healthy | `component %s: waiting for it to be healthy before retiring its Components` |
| Tombstone | `Waiting for vela-agent on cluster %s to collect the resources of Component %s/%s (tombstone, revision %d)` |

Errors:

| Message |
| --- |
| `component %q is a Terraform component, which cannot be dispatched as a Component yet` |
| `component dispatch is on, but the controller has no component signing keys` |
| `loading the component signing key: ...` |
| `dispatching component %s/%s to cluster %s: ...` |
| `reading component %s on cluster %s: ...` |
| `component %s on cluster %s belongs to something else (%s=%q, not %q)` |
| `writing the tombstone for component %s/%s: ...` |
| `no component keys to open a sealed observation with` |
| `retiring the Components of component %s: ...`, `handing component %s to its Components: ...`, `dispatching component %s without adoptFrom: ...`, `signing the Components of component %s with key %s: ...` |

### 5.10 The `Handover` condition

```go
// handoverAndStateKeep, application_controller.go
var previous *condition.Condition
for i := range app.Status.Conditions {
	if app.Status.Conditions[i].Type == handoverCondition {
		previous = &app.Status.Conditions[i]
	}
}
if previous != nil && previous.Status != corev1.ConditionTrue {
	waits = append(waits, handler.tombstoneWaits...)
}
switch {
case inProgress || err != nil || len(waits) > 0:
	// False, InProgress, waits joined by "; "
case previous != nil:
	// True, Complete
}
```

Tombstone waits count toward the condition only while a handover is underway, so an ordinary component removal never
reads as a handover.

---

## 6. Rules that are easy to get wrong

| Rule | Why the obvious approach fails |
| --- | --- |
| Read a spoke's Components with `multicluster.NewClusterReader`, never the manager's API reader | The API reader reads the hub whatever cluster the context names: the hub saw NotFound, dispatched revision 1 on every reconcile and waited for ever |
| Read Components, their status and the keys as the hub, not the requester | Under authentication, cluster-gateway refuses proxy reads for an identity without proxy rights |
| Run admission on every resource inside the Component, not on the Component and Secret | Otherwise a tenant Application puts a cluster-scoped object, or one in `vela-system`, on a spoke the in-process path refuses |
| Run the same admission in the tracker check as in dispatch | The chain changes the objects; without it the two would compute different payloads and redispatch for ever |
| The deploy step's health check requires the tracker to hold the current render | Reading only the live Component's last report let a spec change go undispatched and the step succeed on the old revision |
| A Component's name always carries a hash of every part, trimmed to 63 characters | vela-agent labels what it applies with the name; dash-joined names collide (`web` + replica `eu` against `web-eu`) |
| Each placement has its own `-cp` name, including the namespace | All `-cp` Components live in the Application's namespace: one component in two namespaces of one cluster overwrote one shared Component |
| Write the payload Secret and the Component in two dispatches | `Dispatch` applies a batch in parallel, so the order would not hold |
| Strip `app.oam.dev/cluster` from payload objects | The keeper routes by that label, so vela-agent would write to another cluster |
| Keep `dispatched-at` while the spec is unchanged, and name the write time in the late message | Elapsed time in the message wrote a new event and rewrote the status on every reconcile |
| A dispatched Application does not prune on a refresh | The prune compared rendered resources with tracked Components and tombstoned the live Component |
| Policy labels and annotations re-dispatch for a dispatched Application | Relabelling the tracker's recorded manifests relabels the Component, not what vela-agent applied |
| Re-dispatch (PostDispatch, handover, re-sign) at each placement read from the live Components | The Application's spec carries no replica key: a replicated component got a stray unreplicated Component |
| Writes in a reconcile replace the kept copy of the Component | A stale copy would reuse a revision number for a different spec, and vela-agent would skip it |
| Look for an existing `Handover` condition by scanning, not `GetCondition` | `GetCondition` returns a zero condition of the asked type, so every Application reported `Handover=True` |
| The in-process PostDispatch apply also adopts from the component's Components | A hand-back with a PostDispatch trait failed on a resource its Component still controlled |
| The in-process PostDispatch apply sets the OAM contract | Without it, an unnamed trait output failed to apply, and its labels differed from vela-agent's render |
| An unverified status from a dispatch-only cluster is emptied, not rejected | It must read as not yet applied, so the hub waits, tombstones included, rather than act on a forgery |
| The tombstone hook waits only on Components the hub signed for this Application | Anything else is no tombstone's to wait on; its delete goes through as the requester |
| A change of dispatch mode is a new revision, but an in-process hash is unchanged | Toggling the annotation minted no revision, so a finished workflow never re-ran; folding the mode in always would have changed every existing Application's hash |
| Finish a handover before each state keep, suspended workflows included | State keep would re-apply the old owner's records; a suspended workflow left the handover half done |

---

## 7. Interfaces with the other KEPs

| Seam | Who calls whom, through what | Rule |
| --- | --- | --- |
| 2.1 API | The hub builds `v1alpha1.Component` and its payload with `componentdispatch.IndexEntry`, `EncodePayload`, `SameSpec`, `Signer.Sign`, and lists with `ExpandComponents` | The signature covers namespace, name and spec in canonical JSON; metadata (labels, `dispatched-at`) is outside it |
| 2.2 vela-agent | The hub writes spec; vela-agent writes status: `observedRevision`, `health`, `Ready` (reasons incl. `WorkloadUnhealthy`, `TraitUnhealthy`), `PostRendered`, `observed`, `sealedObserved`, `sealedWith`, `resources`, `signature` | The hub reports health only when `observedRevision == revision`; a tombstone's `observedRevision` is set only after collection; vela-agent applies as `spec.requester`; it adopts only from `spec.apply.adoptFrom` |
| 2.4 delivery | No Dispatcher is built. The hub delivers with the resource keeper's `Dispatch`, with the Component's cluster in the context: the hub itself for `local`, cluster-gateway for any other | Secret before Component; both recorded in the Application's ResourceTracker |
| 2.5 keys | `ComponentKeys.Ring(ctx)` (`componentdispatch.HubKeys{Client, Reader, Namespace}`) gives `Active`, `Signer()`, `Trusted()`, `Open(keyID, sealed)`; `trustStatus` reads the cluster Secret's status key | Sign with the active key; trust any of the ring's keys when deciding what is the hub's own; re-sign whatever another key signed; verify status only on dispatch-only clusters |

---

## 8. Tests

### Unit (`pkg/controller/core.oam.dev/v1beta1/application/`)

| File | Covers |
| --- | --- |
| `component_dispatch_test.go` | Names (`TestComponentNames`, `TestControlPlaneNamesAreOnePerPlacement`, `TestComponentNamesAreValidAndOnePerPlacement`); packaging on the hub and the `-cp` split; signed Component and payload; no cluster label in the payload; observations (none unread, what others read); rebuilding resources from observations; a sealed value that does not open; dispatch mode as a new revision; Terraform refused; the late report; keys and each Component read once per reconcile; what vela-agent says stops a Component; render interval pacing; admission of what a Component carries |
| `component_agent_wait_test.go` | Health-only reconciles until vela-agent reports; requeue at the health interval; render on an Application change; render every render interval; forget on delete; no waits without dispatch |
| `component_key_watch_test.go` | Re-sign on an active-key change; every dispatched Application enqueued |
| `component_status_trust_test.go` | A dispatch-only cluster's status trusted only when its vela-agent signed it |
| `policy_rollout_test.go` | Policy metadata in the context hash only for dispatched Applications |
| `app_policy_propagation_test.go` (envtest) | A changed `apply-data-changes` label reaches a dispatched component's resources through its next Component revision, with no new ApplicationRevision |

### Other packages

| File | Covers |
| --- | --- |
| `pkg/resourcekeeper/before_delete_test.go` | `BeforeDelete` holds GC (tracker unfinished) and makes `Delete` return `ErrDeletePending`; not run when a shared resource passes to another sharer |
| `pkg/resourcekeeper/own_objects_test.go` | `OwnObject` / `OwnRecord` act as the keeper, others as the requester |
| `pkg/appkeeper/share_test.go` | An Application and a Component share a resource; `adoptFrom` keeps the UID and moves labels |
| `pkg/workflow/providers/query/handler_test.go` | VelaQL lists what vela-agent applied for a dispatched component, not its Component or payload |
| `references/cli/revision_test.go` | The VelaQL view templates still parse with the chart's `agent.only` guards in them |

### envtest (`component_dispatch_envtest_test.go`)

Runs the hub reconciler and a vela-agent reconciler against one envtest API server.

| Spec | Proves |
| --- | --- |
| delivers an annotated Application's component as a signed Component, and reports its health | dispatch, signing, revision kept and bumped, health |
| reports the same health as the in-process path | parity |
| answers a read of a dispatched component from what vela-agent observed, opening what it sealed | 4.8 |
| leaves a dispatched component's Components to vela-agent when components are re-applied outside the workflow | no prune on refresh |
| re-signs a settled Component with the active key after a rotation, at the same revision | 4.10 |
| has vela-agent render a PostDispatch trait once the workload is healthy, in the same revision | 5.6 |
| renders a PostDispatch trait's outputs on vela-agent exactly as the hub renders them in-process | render parity |
| has vela-agent render a replicated component's PostDispatch trait in each replica's Component | replica keys |
| hands an in-process component over to vela-agent and back, keeping every resource | 4.9, UIDs unchanged |
| finishes handing a component over while its workflow is suspended | handover before every state keep |
| collects a removed component, and a deleted Application, through signed tombstones | 4.5 |
| says when nothing on a cluster applies a Component in time, and carries on when vela-agent does | 5.9 |
| dispatches a changed spec from a deploy step, which then waits on vela-agent | the tracker check |

Run with envtest assets for Kubernetes 1.31.0: `KUBEBUILDER_ASSETS=<assets dir> go test ./pkg/controller/core.oam.dev/v1beta1/application/ -run TestAPIs -ginkgo.focus 'Component dispatch'` (`TestAPIs` is the package's Ginkgo suite), or the whole package.

### e2e (`test/e2e-multicluster-test/multicluster_component_dispatch_test.go`, label `component-dispatch`)

| Spec | Proves |
| --- | --- |
| delivers each placement as a Component, has vela-agent render its PostDispatch traits, and collects them on delete | local and worker, revision 1 carries `expose`, `status.resources` with definitions, `vela status --tree` lists resources not Components, delete collects everywhere |
| reads a dispatched producer on another cluster | cross-cluster `$(component.x)` |
| keeps a control-plane-only trait's resources on the hub, in a Component of their own | the `-cp` split |
| hands an in-process component to vela-agent and back, keeping every resource | handover on real clusters (skipped with `E2E_DISPATCH_ONLY`) |
| signs every Component with a new key on request, and retires the old one once none carries it | rotation |
| stops trusting a revoked key on every cluster at once, and signs its Components again | revocation |

`make e2e-multicluster-test` filters these out (`!component-dispatch`). `make e2e-setup-component-dispatch` installs the
hub (gate and `enableCelExpressions` on) and the worker (`agent.only=true`, `agent.clusterName=cluster-worker`,
`agent.producers={$(E2E_WORKER_PRODUCER)}`, default `kubernetes-admin`); `make e2e-component-dispatch-test` runs them.
CI runs both in the `e2e-component-dispatch-tests` job of `.github/workflows/e2e-test.yml` on two kind clusters
(`kind`, `worker`). Variables: `E2E_HUB_CONTEXT`, `E2E_WORKER_CONTEXT`, `E2E_WORKER_PRODUCER`, `E2E_IMAGE_REPOSITORY`,
`E2E_IMAGE_TAG`, `E2E_WORKER_KUBECONFIG` (the kubeconfig the suite joins the worker with), and for a dispatch-only run
`E2E_DISPATCH_ONLY=true` with `E2E_WORKER_DIRECT_KUBECONFIG` and producer
`system:serviceaccount:vela-system:vela-dispatch`.

### Not tested

| Gap |
| --- |
| Draining a dispatched Application (moving its Components off a cluster) is untested, and no drain operation exists on this branch |
| A cluster leaving a dispatched Application's topology: it goes through the same tombstone path as a removed component, but no spec covers it |
| The `UnverifiedComponentStatus` and `ComponentNotApplied` events are not asserted, only the status messages |
| The sharded hub (`--enable-sharding`) with dispatch: the CI job runs an unsharded hub |

### Live scenario (two k3d clusters)

```bash
# Build an image from this branch and make two clusters on one network.
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o manager ./cmd/core
printf 'FROM alpine:latest\nCOPY manager /usr/local/bin/manager\nCOPY entrypoint.sh /usr/local/bin/\nENTRYPOINT ["entrypoint.sh"]\nCMD ["manager"]\n' > Dockerfile.dev
docker build -t vela-core-test:dev -f Dockerfile.dev .
docker network create cd-e2e
for c in cd-e2e-hub cd-e2e-worker; do
  k3d cluster create $c --image rancher/k3s:v1.37.3-k3s1 --network cd-e2e --no-lb \
    --k3s-arg '--disable=traefik@server:0' --kubeconfig-update-default=false --wait
  k3d image import vela-core-test:dev -c $c
done
k3d kubeconfig get cd-e2e-hub > hub.yaml
k3d kubeconfig get cd-e2e-worker > worker.yaml
# The hub reaches the worker over the shared network.
sed -E 's#server: https://[^ ]+#server: https://k3d-cd-e2e-worker-server-0:6443#' worker.yaml > worker-internal.yaml

# Hub with the gate; worker as vela-agent alone, admitting the identity the hub joins with.
KUBECONFIG=hub.yaml:worker.yaml make e2e-setup-component-dispatch-install \
  E2E_HUB_CONTEXT=k3d-cd-e2e-hub E2E_WORKER_CONTEXT=k3d-cd-e2e-worker \
  E2E_WORKER_PRODUCER=system:admin E2E_IMAGE_REPOSITORY=vela-core-test E2E_IMAGE_TAG=dev

# Either the suite (it joins the worker as cluster-worker itself) ...
make vela-cli
PATH=$PWD/bin:$PATH KUBECONFIG=hub.yaml E2E_WORKER_KUBECONFIG=worker-internal.yaml make e2e-component-dispatch-test

# ... or by hand.
KUBECONFIG=hub.yaml vela cluster join worker-internal.yaml --name cluster-worker
kubectl --kubeconfig hub.yaml create ns cd-live; kubectl --kubeconfig worker.yaml create ns cd-live
```

```yaml
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: shop
  namespace: cd-live
  annotations:
    app.oam.dev/dispatch: component
spec:
  components:
    - name: web
      type: webservice
      properties:
        image: nginx:1.27-alpine
      traits:
        - {type: scaler, properties: {replicas: 2}}
        - {type: expose, properties: {port: [80]}}
  policies:
    - name: both
      type: topology
      properties: {clusters: [local, cluster-worker], namespace: cd-live}
```

| Step | Command | Expect |
| --- | --- | --- |
| Dispatch | `kubectl --kubeconfig hub.yaml apply -f shop.yaml` | `components.core.oam.dev` `shop-web-local-<hash>` on the hub and `shop-web-cluster-worker-<hash>` on the worker, each with a `-payload` Secret; Application `running` |
| Resources | `vela status shop -n cd-live --tree` | `Deployment/web` and `Service/web` on both clusters, no `Component/` or `-payload` |
| Late agent | `kubectl --kubeconfig worker.yaml -n vela-system scale deploy kubevela-vela-core --replicas=0`, then change `replicas` | after 2m, the service message and a `ComponentNotApplied` event: `waiting since <T> for vela-agent on cluster cluster-worker to apply revision 2 of Component cd-live/shop-web-cluster-worker-<hash> (last applied 1)`; scale back to 1 and it goes `running` |
| Handover back | remove the `app.oam.dev/dispatch` annotation | `Handover` `InProgress` then `Complete`; the Deployment's UID unchanged; Components and payloads gone |
| Handover forward | put the annotation back | Components carry `spec.apply.adoptFrom: Application/cd-live/shop`, then a revision without it; UIDs unchanged |
| Delete | `kubectl --kubeconfig hub.yaml -n cd-live delete application shop` | each Component gets a signed tombstone (`spec.delete: true`), then goes; the Deployment goes on both clusters |
| Clean up | `k3d cluster delete cd-e2e-hub cd-e2e-worker; docker network rm cd-e2e` | |

---

## 9. Decisions

| Chosen | Rejected | Why |
| --- | --- | --- |
| The hub renders; vela-agent applies, tracks and health-checks | vela-agent renders `type` and `properties` | Workflows, policies, configs and Secrets live on the hub |
| Gate plus per-Application annotation | gate alone | One Application moves across without moving all |
| One Component per component per cluster | one per component, all clusters | Each cluster reports and collects on its own |
| Revision from the live Component, bumped only on a spec change | the Application's generation | The generation bumps with no change and vela-agent would re-apply |
| Component and payload in the placement namespace on the target cluster | the Application's namespace (may not exist on a spoke); `vela-system` | |
| Control-plane-only trait objects of a remote placement in a hub `-cp` Component | stay in-process | Nothing is applied outside a Component |
| `-cp` name always carries the namespace and a hash | namespace only when not the app's; hash alone | Readable and never ambiguous |
| `BeforeDelete` keeper hook, tombstone written by the hub | a hub-side sweep before GC | One delete path for GC, `Delete` and state keep |
| Wait for ever on an unanswered tombstone, and say why | time out then bare delete | Nothing is orphaned silently |
| Handover by signed `adoptFrom`, finished before each state keep | the hub relabels through the gateway; success path only | In place, UIDs kept; a suspended workflow finishes too |
| A mode change is a new revision, folded into the hash only when set | restart the workflow on the same revision | Existing Applications' hashes unchanged |
| PostDispatch traits rendered by vela-agent from `spec.postRender` | a second revision rendered by the hub once healthy; a separate `-post` Component | The hub's per-reconcile re-render put live Application annotations in the payload, so an annotation edit rolled out a revision; and it does not work for pull |
| Reads answered from `status.observed`, Secrets sealed to the hub | read live objects through the gateway | Breaks under pull; a Secret must stay confidential |
| Late agent: report and keep waiting, 2m default, two messages | fail the step; never-observed only | An agent that comes back carries on with no manual step |
| Render at most every 5s while waiting, read Components every 1s | render on every requeue | Every render costs the whole Application |
| Carry the requester to vela-agent; the hub writes its own objects as itself | write everything as vela-core after the admission check | The spoke's RBAC for that identity bounds each Component |
| Ownership by signature | suffix or kind matching; recomputing the name hash from labels | A workflow can write `x-payload`; the `-cp` namespace is hashed but not labelled |
| Terraform components refused | port the Go health special case | Health CUE first |

Open:

| Open |
| --- |
| PostDispatch outputs vela-agent renders are not held to the hub's admission checks; only `spec.requester`'s RBAC bounds them |
| A PostDispatch trait whose outputs another component reads |
| Delivery by a Dispatcher (KEP-2.4), OCM and pull |
| The dispatch-only credential still reads every Secret on the spoke (KEP-2.5) |
| Any new ApplicationRevision gives every Component a new revision (`appRevision` in the health context) |
| prism's resource views still show the Component |

---

## 10. Differences from the design (README vs code)

Only differences that still stand between [README.md](README.md) and the code are listed.

| README says | Code does |
| --- | --- |
| Hub Reconcile Pipeline, step 2d: write the Component "signed, at the next revision" | The revision moves to `live + 1` only when `SameSpec` finds the spec changed; an unchanged spec is signed again at the live revision, keeping `dispatched-at` (5.3) |
| Rendering table and trait stages: PostDispatch traits go to `spec.postRender`, rendered by vela-agent | Only with `MultiStageComponentApply` on. With it off, the hub renders PostDispatch traits with the workload into the payload, and none of the PostDispatch refusals run (5.6) |
| "A change that cuts no revision, such as an annotation, dispatches nothing" | True of the workflow path. Out of the workflow, the source and policy-context refreshes (`reapplyComponents`) re-dispatch with no new ApplicationRevision, and for a dispatched Application a policy's labels and annotations count as context (4.11). Re-signing (4.10) and the end of a forward handover (4.9) also dispatch again |
| Watching: "Any change to the Application itself renders at once" | `waitOnlyOnAgent` renders at once on a change of UID, generation or annotations, or a deletion. A label-only edit renders when the wait lapses, within one render interval (4.4) |
| Trait Injection from Policies: policies "attach traits to matching Components before dispatch" | No such mechanism is added on this branch. Policies act as upstream: `override` patches components and their traits before the render |
