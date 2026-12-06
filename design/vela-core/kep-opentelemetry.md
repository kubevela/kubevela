# KEP: OpenTelemetry for KubeVela

**Authors**: Anoop Gopalakrishnan

**Status**: Draft (revision 2, after design review)

**Created**: 2026-12-05

**Last Updated**: 2026-12-06

> **Status**: Design proposal. Names, config keys and budgets may change during
> review.

## Summary

KubeVela knows which Application revision, policy, placement decision,
component, trait and workflow step produced every Kubernetes operation it
performs. A generic controller trace cannot reconstruct that causality;
KubeVela can, and preserving it on telemetry is this KEP's central promise.
One shared implementation in `kubevela/pkg` emits OpenTelemetry traces,
configured only through the standard declarative configuration file
(`OTEL_CONFIG_FILE`), off by default and constructing nothing when off. A
Weaver registry under `kubevela.*` defines the vocabulary with generated Go
constants. Application teams opt workloads in through a trait driving the
OpenTelemetry Operator. Existing Prometheus metrics, dashboards, log formats
and the definition-visible `context.spanID` are untouched.

The flagship question a trace must answer in one lookup: *"revision 12 of
`claims` deployed `api` to Toronto; which policy selected Birmingham, which
namespace did it resolve to, and did that copy wait on a dependency, fail
dispatch, or fail its health check?"*

## Motivation

`vela status --tree --detail` and the MCP diagnostics already answer *what is
true now*. What is missing is historical timing and causal evidence across
controllers: which stage of which attempt was slow, what a failed 03:00
delivery did before self-healing, whether slowness was KubeVela's or a
managed cluster's, what each dispatched resource's provider did. Condensed
user stories (S1–S8): find where a run is stuck now (S1); attribute a
regression to a stage (S2); split time by destination cluster (S3); see cuex
provider and in-process Helm work (S4); know what happened to each dispatched
resource — action, observed health, and whether the step required it (S5);
retain failed/slow attempts within a defined retention window (S6);
correlate logs, events and status to an attempt (S7); opt workloads into
telemetry without OTel config (S8).

### Goals

- One SDK bootstrap in `pkg`; vela-core, its webhooks, the vela CLI and the
  workflow controller use it; other repos adopt on their own schedule.
- Off by default; nothing constructed when off; bounded non-blocking export.
- An identifiable **delivery attempt** as the unit of tracing, carrying OAM
  identity (component, trait, placement, target) on every relevant span.
- A versioned `kubevela.*` vocabulary (Weaver registry in `pkg`) with CI
  validation and generated constants.
- The same `telemetry` Helm block in every chart.
- Opt-in workload instrumentation via the refreshed addon and a new trait.

### Non-Goals

- Replacing or renaming any Prometheus metric, label or dashboard.
- OTel metrics/logs signals from our binaries (vNext dependencies).
- A span per API call or per idle reconcile.
- Default modification of user pods (trait-only, per owner decision).
- Recording operator identity on actions without a trusted audit source.

## Proposal

### Architecture

```mermaid
flowchart LR
  subgraph pkg["kubevela/pkg"]
    B[otel bootstrap<br/>otelconf + OTEL_CONFIG_FILE]
    R[Weaver registry<br/>pkg/semconv] -->|weaver generate| C[Go constants]
  end
  C --> B
  B --> VC[vela-core + webhooks]
  B --> CLI[vela CLI]
  B --> WF[workflow controller]
  VC & WF -->|OTLP, batched| COL[Collector<br/>tail sampling]
  CLI -.only when user configures.-> COL
  COL --> BE[(any OTLP backend)]
  OP[OTel Operator addon] -->|Instrumentation CRD| UP[user pods<br/>opt-in trait]
  UP -->|app traces, kubevela.app.* attrs| COL
```

### Three lifecycles, short spans, one logical timeline

Review established that a single open root span cannot honestly cover a
delivery: pre-workflow failures (policy transform, parse, revision
preparation, policy application) happen before any workflow exists; embedded
Application workflows and standalone WorkflowRuns have separate paths; and
post-run work (health evaluation, state-keeping, GC) continues after
`doWorkflowFinish`. A restored SpanContext is non-recording by the OTel API,
so an open root also cannot survive a restart. The model is therefore:

```mermaid
flowchart TD
  A["delivery.attempt timeline<br/>keyed by kubevela.attempt.id"]
  A --> PRE["attempt.stage spans<br/>policy transform, parse, revision,<br/>apply-policies — may fail with NO workflow"]
  A --> WE["workflow.execution span(s)<br/>embedded or standalone; own outcome"]
  WE --> ST["workflow.step<br/>kubevela.component.name, .placement.policy,<br/>.target.cluster/.namespace, .replica.key"]
  ST --> AP["resource.apply (action)"]
  ST --> H["health observation events<br/>ready | unhealthy | unknown |<br/>not_applicable | not_observed"]
  A --> POST["post-run: health eval, statekeep, GC"]
  A --> SUM["delivery.summary span<br/>terminal outcome from lifecycle state"]
  A -. span link .-> RA["reconcile.action spans (later)<br/>corrective apply, deletion — span-link to attempt"]
```

- **A delivery attempt** begins with the first state-changing work of a
  reconcile, before policy and parse, so a failure with no revision and no
  workflow still produces a findable attempt with the responsible stage and
  definition. **`kubevela.attempt.id`** and the attempt's **trace context**
  are minted in memory at attempt start — before any workflow context
  exists — and persisted into the workflow context when it is first
  created; the id rotates when a run restarts on the same revision (restart
  operations reuse the context ConfigMap, so app UID + revision cannot
  identify an attempt). An attempt that fails before a workflow context
  exists is single-reconcile by construction: its exported spans and
  `delivery.summary` already carry the attempt id and app identity, which
  is what A1 asserts — findability needs no durable record there, and its
  retry is correctly a distinct attempt. Persistence exists to keep
  identity across reconciles and restarts mid-run, which presupposes a
  workflow context.
- **Spans are short and end where the work happens** — no span stays open
  across reconciles or crashes. Every span carries the attempt id, and the
  whole attempt shares **one trace id**: each reconcile pass's
  `delivery.attempt` root starts with the persisted attempt trace context
  as its remote parent (continuing a restored, non-recording context is
  standard W3C propagation — nothing stays open). Tail sampling decides per
  trace id, so this is what lets the collector keep or drop an attempt as a
  unit; an attribute alone is invisible to per-trace samplers. The backend
  assembles the timeline by that shared trace and the attempt id, not by
  one long root. Within one reconcile, the `delivery.attempt` span is the
  root of that reconcile pass alone — it groups the pass's stage and
  workflow spans and ends with the reconcile, never outliving it. A `delivery.summary` span is emitted
  from lifecycle state when the attempt reaches a terminal state, by
  whichever process observes it.
- **Workflow execution** is its own span with its own outcome, wired in both
  the Application controller (embedded) and the WorkflowRun controller
  (standalone).
- **Later reconciles that act** (health transition observed, corrective
  apply, finalizer/GC deletion) emit short `reconcile.action` spans
  span-linked to the originating attempt and revision. Idle reconciles emit
  nothing.
- **Storage modes**: with the in-memory workflow context
  (`--optimize-enable-in-memory-workflow-context`), a crash loses the
  attempt correlation along with the workflow state it already loses today;
  the KEP documents this and the harness tests both modes. Durable mode
  preserves attempt identity across restart; the second run of the same
  revision is a distinct attempt.
- **Stuck-now (S1)** is served by state, not open spans: the attempt id and
  current blocked condition appear on Application/WorkflowRun status and the
  existing `vela status` / MCP diagnostic surfaces, so an operator finds a
  suspended or stuck run during the incident; traces provide the history.

### Action, observed health, and the gate — separately

"KubeVela already watches everything it dispatched" was too strong: watches
cover Applications, ResourceTrackers and PolicyDefinitions; health is read
by KubeVela's definition-specific logic (including the Terraform adapter's
`status.apply.state`), and transitions between reads are not observed. The
model records three separate facts per dispatched resource, reusing the same
health decision that drives the Application:

1. **Action** — `resource.apply`: applied or failed to apply, with OAM
   identity attributes.
2. **Observed health** — events with explicit states `ready`, `unhealthy`,
   `unknown`, `not_applicable` (no readiness concept), `not_observed`;
   timing is *dispatch to first observed ready*, never presented as provider
   execution time.
3. **The gate** — whether the step required health (`waitHealthy`); a
   non-waiting step with pending health is a success, not an Error.

Outcome and reason are **controlled codes from the registry**; raw condition
messages, provider errors and authored health text stay off signals (they
can carry secrets or other tenants' details — R11) and remain reachable
through the operator's existing, permission-scoped paths (Prism/VelaQL).

**Definitions.** `definition.render` spans cover all resolved definition
types — Component, Trait, Policy, WorkflowStep, **Source**, and the legacy
WorkloadDefinition fallback — identified by deployed definition name and
revision, independent of authoring language (DefKit or CUE). The native
`helmchart` path is instrumented in its in-process Go provider,
distinguishing fetch/validate from install/upgrade, so Helm work is never
misattributed to CUE. cuex external HTTP calls are timed on the client side
regardless of whether the far end has an SDK; the existing `X-Vela-*`
invocation context is preserved on the wire and excluded from telemetry.

**Provenance and downstream controllers.** Dispatch stamps
`telemetry.kubevela.io/traceparent` + the attempt id when it *creates* a
resource. The KEP specifies its exclusion from render hashes,
ResourceTracker desired state, last-applied comparisons and the replace
path (the applicator hashes desired objects, so this must be explicit, not
assumed). Owned controllers (terraform-controller) consume it only during
provisioning of that generation. For Application-of-Applications, the
parent's dispatch links to the child's *own* attempt; the annotation is
filtered from forwarded annotations so grandchildren are not blanket-tagged,
and an independent child redeploy is a new attempt. cluster-gateway gets
request-level W3C propagation on the proxy path only — it proxies requests
and does not own resource lifecycles.

### Requirements and their proving checks

The harness (`pkg/hack/otel-eval`, `make otel-eval`) implements these; each
must fail before build. Acceptance scenarios A1–A8 below are the
integration-level contract.

| # | Requirement | Check |
|---|---|---|
| R1 | Off by default: nothing constructed, no goroutines; measured overhead bounded (not "provably free") | off-switch test; benchstat upper bound vs baseline |
| R2 | One effective configuration path: `otelconf.NewSDK` (which itself reads `OTEL_CONFIG_FILE`); bootstrap adds the unset/empty fast path and fail-safe on malformed files (log, run with telemetry off) | unit tests: unset, valid, malformed |
| R3 | Export never blocks reconcile; controllers **reject** configurations with a synchronous simple span processor | config validation test; stalled-exporter + full-queue test with reconciliation latency bound |
| R4 | Attempt identity and trace context: one attempt id and one trace id per attempt, stable within it, rotated on restart-of-same-revision, behavior defined in both context storage modes | A2 |
| R5 | Spans end where work happens; bridge covers the 13 existing `Fork` timer sites; explicit instrumentation at decision points (parser, step-group, for-each, placement) with correct parents and ended spans for grouped, parallel, failed and retried steps | golden-trace asserts parent ids + ended spans |
| R6 | Idle reconcile emits zero spans | golden test |
| R7 | W3C propagation incl. cuex; existing cuex library behavior contract stated (lazy default provider retained for library users until a major; `X-Vela-*` context preserved, excluded from telemetry) | integration + existing tracer tests keep passing |
| R8 | All names from the registry | `weaver registry check` + `live-check` |
| R9 | No **new** object-name metric labels; compare against the shipped baseline with existing gates enabled (`app_name` labels exist today) | baseline-diff label scan |
| R10 | Attribute values capped (256 chars); caps are not sanitization — free text stays off signals | golden test |
| R11 | No secrets, parameters, CUE content, raw condition/provider messages on any signal; outcome codes only | marker tests on failure paths incl. provider errors, not just successful renders |
| R12 | No extra API-server calls; hub and member API traffic compared on/off | fake-client counters + A6 traffic diff |
| R13 | Overhead ≤ 2% (ratio 0.1) / ≤ 5% (1.0) as provisional upper bounds | benchmark + benchstat |
| R14 | Reference-run budget (3 components, 10 resources): ≤ 200 spans / ≤ 128 KiB; ≤ 3 spans per extra resource; above the aggregation threshold, bounded counts with failures still identifiable (resolves the old R14/R17 conflict) | span/byte counters |
| R15 | Identical `telemetry` block across charts | chart key-diff |
| R16 | CLI emits nothing unless configured; counted as telemetry-attributable I/O (vela's own I/O excluded) | instrumented CLI test |
| R17 | Action/health/gate recorded separately; `waitHealthy: false` success is never an Error; Terraform outcome comes from KubeVela's Terraform health logic | A5 |
| R18 | Creation-time provenance excluded from hashes/diffs/replace and from forwarded annotations; parent→child attempt link for app-of-apps | A8 + second-apply and replace-path tests |
| R19 | OTel correlation uses `trace_id`/`span_id` log fields; legacy `spanID` (a definition-visible surface) unchanged | log-field test incl. `context.spanID` in a definition |
| R20 | The trait instruments exactly the opted-in workload in a member cluster with correct app/component/revision/destination identity; missing-operator and unsupported-workload behavior specified | A8 |

### Acceptance scenarios (harness integration tests)

| # | Scenario | Criterion |
|---|---|---|
| A1 | Policy/definition fails before workflow creation | the failed attempt is findable with responsible stage + definition; no workflow, no new revision |
| A2 | Controller dies during approval; same revision restarted; both storage modes | fresh process produces the documented timeline; next attempt distinct; exported roots/parents verified |
| A3 | Run suspended now, fails hours later | blocked state discoverable pre-resume via status surfaces; real-collector test shows exactly what survives a late decision |
| A4 | One component fans out to two namespaces with a dependency and a retry | every decision carries component, placement, destination, attempt; waiting time distinguished from work |
| A5 | Mixed health: `waitHealthy: false`, no-readiness resource, Terraform, custom health, 499/500/501 resources | no false errors; aggregation bounded; failures identifiable |
| A6 | Collector outage, slow export, malformed config | reconcile/admission latency bounds hold; drops measured via the SDK batch-processor self-observability metrics (explicitly enabled, meter provider wired, operator-visible name documented) |
| A7 | Legacy surfaces: CUE `spanID`, cuex invocation context, existing Prometheus series, two namespaces with same-named Applications | all unchanged; same-named Applications disambiguated by `kubevela.app.namespace` + attempt id on their delivery spans |
| A8 | Nested Application + managed-cluster workload opt-in | parent links to child attempt; independent child redeploy distinct; only opted-in workload instrumented in the intended cluster |

### Semantic conventions

Registry at `pkg/semconv/registry/` (manifest depending on
`https://opentelemetry.io/schemas/1.45.0`), Go constants via
`weaver registry generate`. Attribute keys under `kubevela.*` — identity:
`kubevela.attempt.id`, `.app.name`, `.app.namespace` (the Application's own
namespace; `.target.namespace` is where resources land), `.apprev.name`,
`.component.name`, `.trait.type`, `.definition.name/.revision`,
`.placement.policy`, `.target.cluster`, `.target.namespace`, `.replica.key`,
`.step.name/.type`, `.resource.kind/.name`, plus stable official `k8s.*` by
`ref`. `kubevela.app.name` and `.app.namespace` are **required** on
`delivery.attempt` and `delivery.summary` spans — the registry marks them
required, and A7 asserts them end to end. Span/event
names are short `domain.action` registry entries; live-check enforces both.
Object names may appear on spans, never on new metric labels (R9).

## Best practices

Followed: otel-go v1.48.0 pinned everywhere (closing 1.44/1.46/1.47 drift),
spec-default batch processor, semconv v1.45.0, stable k8s attributes,
W3C-only propagation. Deviations: (1) `otelconf` v0.28.0 is pre-1.0 — sole
implementation of the fixed surface; wrapped in `pkg/otel`. (2) tail
sampling is beta — addon-only. (3) logs/OTel-metrics deferred (exporters
experimental). (4) `parentbased_traceidratio` maps to `TraceIdRatioBased`,
which the OTel spec marks deprecated while the pinned configuration library
still supports it — documented compatibility choice, revisited with
composite samplers. The `init()` provider in cuex `tracer.go` becomes lazy
rather than removed, preserving the library's tested standalone behavior.

## Performance and cost

- **Off**: nothing constructed; benchstat establishes an upper bound.
- **On**: R13 budgets, provisional until the phase-3 baseline on a
  representative workload.
- Export batched, bounded queue drops on overflow, flush-with-deadline on
  shutdown; accepted-config subset enforced (R3). Queue drops are
  operator-visible through the SDK batch-processor self-observability
  metrics, explicitly enabled and named in the addon docs (A6).
- **Volume**: idle reconciles never traced. Two modes: addon tail-sampling
  tier → head `always_on`, collector keeps exported failed/slow attempts
  **within its documented decision window** (`decision_wait`, late-arrival
  and eviction behavior stated; long suspensions tested in A3) plus 10% of
  the rest. Without the tier: head ratio 0.1, S6 scoped to that subset.
- **Budgets**: R14; attribute cap 256 chars (R10); no new metric series.
- **In-cluster**: smallest working topology — single-replica collector
  Deployment (requests 100m/256Mi, limits 500m/512Mi to start); costlier:
  DaemonSet agent tier, tail-sampling gateway (`num_traces` memory). The
  addon supports reusing an existing operator/cert-manager/collector.
- **Switches**: unchanged from revision 1 — master `telemetry.enabled`,
  per-signal, per-binary, `sampleRatio` (tail mode forces 1.0), OTLP
  endpoint/TLS, full `telemetry.config` passthrough, feature gate
  `EnableWorkflowRunTracing` (Alpha, off), CLI only via user-set env.

## Rollout

| Repo | Change | Done when |
|---|---|---|
| pkg | bootstrap; registry + constants; `monitor/context` bridge (13 sites) + decision-point spans; cuex lazy provider + klog v2; harness | `make otel-eval`, `make reviewable`, tests |
| kubevela | `Setup` in vela-core/webhooks/CLI; attempt lifecycle in app controller; status/MCP surfaces expose attempt id + trace ref (S1/S7 land here, ahead of any `vela trace`) | A1–A7 |
| workflow | `Setup`; executor gating; standalone WorkflowRun wiring; both storage modes | A2, A5 |
| catalog | rewrite addon in place: operator chart 0.26.0 → 0.130.0, collector + tail-sampling params, trait + `Instrumentation` examples, verified install destination (today's template applies by component name only) | catalog tests + A8 |

Remaining repos as in revision 1 (cluster-gateway = request-level
propagation only; OCM dispatchers need R18-equivalent treatment;
terraform-controller consumes provenance during provisioning; velaux,
kube-trigger, prism, velad, charts, docs site, skills; archive otv;
triage cloudshell/cloud-emulators/kubevela-devex).

## Dependencies (vNext)

OTel logs (klog bridge) and OTel metrics once stable; KEP-2.12
ObservabilityDefinition as a consumer; Cluster Infrastructure KEP — no
conflict: cluster-gateway stays the instrumented transport,
`vela-cluster-core` adopts the same bootstrap, its observability plane and
health gates consume these signals, `k8s.cluster.name` takes the registered
cluster name.

## Alternatives considered

Flags per binary (peer pattern) — second config surface, rejected. One
long-lived root span per run — cannot survive restarts honestly
(non-recording restored contexts), rejected for short spans + attempt id.
Event-assembled deterministic trace IDs (Flux) — breaks standard
propagation, rejected. Per-reconcile traces (Tekton) — loses the delivery
story, tempts status writes, rejected. Separate registry repo (otv) —
nested Go module in pkg instead, carved out at first outer-ring adoption.

## Risks

`otelconf` v0.x breakage (isolated in `pkg/otel`); attempt-lifecycle
coupling to controller internals (guarded by A1/A2); provisional budgets
(re-baselined in phase 3); addon remains experimental pending promotion;
trace deep links and workload-supplied `kubevela.app.*` attributes need a
tenant trust model (Prism-scoped access; traces can expose tenant topology
even without credentials); operator actions recorded as "observed at time
T" — actor identity only if a trusted audit source supplies it.

## Unresolved questions

- Linking a CLI-initiated client trace to the server-side attempt (span
  link from a submitted traceparent).
- Per-binary budget splits after the phase-3 baseline.
- Whether `delivery.summary` should also be emitted for attempts that never
  reach terminal state within a bounded horizon.

## Verified versus asserted

| Claim | Status | Where |
|---|---|---|
| In-memory workflow context mode exists | Verified | `workflow/pkg/context/storage.go:29-44` + controller flag |
| Production `Fork` sites: 11 + 2 | Verified | grep, tests excluded |
| `otelconf.NewSDK` reads `OTEL_CONFIG_FILE` itself | Verified | otelconf v0.28.0 `config.go:102-115` |
| Legacy `spanID` log field, definition-visible | Verified | `pkg/monitor/context/context.go:35` |
| `app_name` metric labels ship today (gated) | Verified | `kubevela/pkg/monitor/metrics/application.go:74,82,89` |
| cuex test depends on default provider | Verified | `pkg/cue/cuex/runtime/tracer_test.go:53-59` |
| `waitHealthy` default-true with false path | Verified | `kubevela/pkg/workflow/providers/oam/apply.go:104-106` |
| Pre-workflow reconcile order; tail-sampler decision window; applicator hashing; addon annotation forwarding | Asserted from design-review citations; proven by A1/A3/R18 tests | review of 2026-12-06 |
| Budgets and overhead numbers | Provisional until phase-3 baseline | `.otel/baseline.md` |

## References

Declarative config & SDK env vars, otelconf, semconv naming & k8s
attributes, Weaver, tail sampling processor, OTel Operator — as linked in
revision 1 (all live-fetched 2026-12-05). Peers surveyed: Argo CD, Argo
Workflows, Tekton, Flux RFC-0011. Format: `design/vela-cli/kep-vela-mcp.md`.
