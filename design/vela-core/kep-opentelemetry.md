# KEP: OpenTelemetry for KubeVela

**Authors**: Anoop Gopalakrishnan

**Status**: Draft

**Created**: 2026-12-05

**Last Updated**: 2026-12-05

> **Status**: Design proposal. Names, config keys and budgets may change during
> review.

## Summary

Every KubeVela binary gains OpenTelemetry tracing through one shared
implementation in `kubevela/pkg`, configured only by the standard OTel
declarative configuration file (`OTEL_CONFIG_FILE`), off by default, free
when off. One trace covers one workflow run. A Weaver registry under a
`kubevela.*` namespace defines the vocabulary; Go constants are generated
from it. Application teams get telemetry for their workloads through an
opt-in trait driving the OpenTelemetry Operator, without writing OTel
configuration. Existing Prometheus metrics, dashboards and log formats are
untouched.

## Motivation

Today a stuck Application means grepping vela-core logs; a slow deploy
means an aggregate histogram naming no application and no stage; a
transient 03:00 failure leaves no evidence. The user stories, referenced as
S1–S8 throughout:

- **S1** — find where a run is stuck in one lookup: which step, and whether
  the time sits in work, suspend or backoff.
- **S2** — split a slow delivery into stages, per application, and name the
  stage that regressed.
- **S3** — tell whether slowness is KubeVela's or a managed cluster's, per
  destination.
- **S4** — see each cuex external provider call a render makes, with latency.
- **S5** — know whether each dispatched resource was created, errored or
  became ready, and how long the provider (ACK, Crossplane, Config Connector,
  terraform-controller) took to materialize it.
- **S6** — keep traces of failed and slow runs for post-incident analysis
  without paying for the no-change reconciles that dominate volume.
- **S7** — correlate logs, events, traces and the Application revision into
  one support timeline.
- **S8** — application teams get telemetry for their workloads without
  writing OTel configuration.

KubeVela has 50 ready-made span sites — the `monitor/context` Fork/Commit
calls — waiting to be connected.

### Goals

- One SDK bootstrap in `pkg`, used by vela-core, its webhooks, the vela CLI
  and the workflow controller; other repos adopt on their own schedule.
- Off by default; zero overhead when off; bounded, non-blocking export when on.
- One trace per workflow run, stages and steps as child spans, W3C context
  propagation end to end (including cuex external providers).
- A versioned `kubevela.*` vocabulary (Weaver registry in `pkg`), with CI
  validation and generated constants.
- The same `telemetry` Helm values block in every chart.
- An opt-in path for user workloads via the refreshed addon and a new
  trait.

### Non-Goals

- Replacing Prometheus metrics or changing any metric name, label or
  dashboard (additive only).
- OTel metrics and logs signals from our binaries (vNext dependencies).
- Tracing every API call or client-go operation.
- Default modification of user pods (trait-only, per owner decision).
- KEP-2.12 ObservabilityDefinition (related vNext work, not a dependency).

## Proposal

### Architecture

```mermaid
flowchart LR
  subgraph pkg["kubevela/pkg"]
    B[otel bootstrap<br/>otelconf + OTEL_CONFIG_FILE]
    R[Weaver registry<br/>pkg/semconv] -->|weaver generate| C[Go constants]
  end
  C --> B
  B --> VC[vela-core]
  B --> WH[webhooks]
  B --> CLI[vela CLI]
  B --> WF[workflow controller]
  VC & WH & WF -->|OTLP, batched| COL[Collector<br/>tail sampling: keep ERROR + slow]
  CLI -.only when user configures.-> COL
  COL --> BE[(any OTLP backend)]
  OP[OTel Operator addon] -->|Instrumentation CRD| UP[user pods<br/>opt-in trait]
  UP -->|app traces, kubevela.app.* attrs| COL
```

### One implementation in pkg

`pkg/otel/bootstrap` exposes `Setup(ctx, Options{ServiceName, Version})
(Shutdown, error)`. With `OTEL_CONFIG_FILE` unset or empty, `Setup` returns
a no-op shutdown and constructs nothing: no exporter, connection or
goroutines. Otherwise it parses the file with
`go.opentelemetry.io/contrib/otelconf` (`ParseYAML` + `NewSDK`), installs the
tracer provider and the W3C `TraceContext` propagator globally, and returns a
shutdown that flushes with a deadline. `otelconf` does not read the env var
itself; our bootstrap does, honoring the spec rule that a set
`OTEL_CONFIG_FILE` supersedes other SDK env vars. The fragile `init()`-installed provider in
`pkg/cue/cuex/runtime/tracer.go` is removed (no provider means the API's
built-in no-op, so off-behavior is unchanged); its klog v1 import is fixed
in passing.

No other repo configures the OTel SDK; binaries call `Setup` in `main`.

### Trace model: one trace per workflow run

```mermaid
flowchart TD
  RT["workflow.run (root)<br/>kubevela.app.name, kubevela.app.namespace,<br/>kubevela.apprev.name, kubevela.workflow.mode"]
  RT --> P["application.parse"]
  RT --> PO["policy.render"]
  RT --> ST1["workflow.step suspend=false<br/>kubevela.step.name, kubevela.step.type"]
  RT --> ST2["workflow.step"]
  P --> DEF["definition.render (per X-definition)<br/>kubevela.definition.name, .kind"]
  ST2 --> D["resource.dispatch<br/>k8s.cluster.name"]
  D --> RD["resource.readiness (per resource)<br/>created &#8594; ready | error<br/>kubevela.resource.kind, status from conditions"]
  ST2 --> CX["cuex.provider.call (external HTTP)"]
  RT --> GC["app.gc.resourcetrackers"]
```

The root span starts when a workflow run instance is generated
(`workflow/pkg/generator/generator.go:91`) and ends at workflow finish
(`application_controller.go:1197`). Runs outlive single reconciles, so the
root's span context is written at run start into the run's ConfigMap-backed
context store (`workflow/pkg/context/context.go:55`): durable, system-owned,
restart-safe. In-memory-only values are never used for trace state, and
nothing is written to the user's Application object (Tekton persists span
context into user-visible `status` and documents the extra etcd writes; we
do not). Stage spans attach under the restored run context. Periodic
reconciles that change nothing never start spans: span creation is gated on
the executor advancing state. Spans appear only at the existing fork points
— `monitor/context` Fork/Commit opens and closes OTel spans when a recording
tracer is installed (31 kubevela and 19 workflow call sites, no rewriting);
tags become attributes only when `span.IsRecording()`, and while recording
the bridge stamps `traceID`/`spanID` onto that context's existing klog lines
— additive fields, formats otherwise unchanged — S7's in-scope mechanism.

cuex external provider calls reuse the `TraceHeaderPropagator`
inject/extract pair (`provider.go:348`, `externalserver/server.go:43`):
provider latency becomes child spans (S4). Webhook spans wrap the admission
handlers. The CLI, when a user has configured telemetry for it,
records its own client-side trace of commands like `vela up`; linking that
trace to the server-side run it causes is an unresolved question (below).

### Definitions and managed resources

Two layers below the workflow carry most "what actually happened?"
questions.

**X-definitions.** Every ComponentDefinition, TraitDefinition,
PolicyDefinition and WorkflowStepDefinition evaluation gets a
`definition.render` span carrying `kubevela.definition.name`, `.kind` and
`.revision` — a slow or failing render names the definition responsible,
and cuex fan-out (S4) becomes attributable.

**Dispatched resources and their providers.** KubeVela dispatches resources
that other controllers reconcile asynchronously — cloud-resource CRs
(Crossplane claims, ACK and Config Connector resources,
terraform-controller `Configuration`s) as much as Deployments. It cannot
instrument third-party controllers, but it already watches everything it
dispatched. Each dispatched resource gets a `resource.readiness` span:
started at dispatch, span status from the terminal condition, condition
message as an event. Readiness spans are **bounded** — an unended span is
never exported — so they end when the enclosing step ends: ready, failed,
or timeout, and a still-pending resource ends with status Error plus a
`kubevela.readiness.pending` event carrying its last condition. Attributes:
`kubevela.resource.kind` (GVK), `kubevela.resource.name`,
`k8s.cluster.name`. Intermediate transitions (`Creating` → `Available`) are
events, not spans (budget R14); after the run, steady-state health stays in
metrics and events, never traces (R6).

**Lifecycle edges.** *Deletion*: a stuck-terminating Application gets the
delivery treatment — the finalizer path (`handleFinalizers`,
`application_controller.go:886`) and resource-tracker GC are spans; a
resource refusing deletion ends its readiness span at the GC retry boundary
with the blocking condition attached, exported rather than trapped.
*Operator actions*: suspend, resume, terminate (CLI or UI) are events on
the root span. *Addons*: `vela addon enable` materializes an Application in
`vela-system`, so addon installs inherit run tracing for free.

**Joining traces across controllers we own.** When dispatch *creates* a
resource, that create — a write that happens anyway — carries a
`telemetry.kubevela.io/traceparent` annotation identifying the creating
run. It is never rewritten afterwards (a per-run value would mutate
otherwise-unchanged resources on every deploy); the dispatch diff ignores
it like other `*.kubevela.io` bookkeeping. Third-party controllers ignore
it; terraform-controller and cluster-gateway consume it only until the
resource first reports ready — later reconciles ignore it, so steady-state
work is never parented to a finished run — and provisioning appears inside
the delivery trace that created the resource.

### Requirements and their proving checks

The harness (`pkg/hack/otel-eval`, `make otel-eval`) implements exactly
these checks; each must fail before the build starts.

| # | Requirement | Check that proves it |
|---|---|---|
| R1 | Off by default: no exporter, no goroutines, no measurable overhead | off-switch test (goroutine + connection count); benchstat vs pre-change baseline shows no significant difference |
| R2 | Configuration only via `OTEL_CONFIG_FILE` | unit test: env unset → no-op; set → SDK built from file; no other config path exists (grep gate: `otel/sdk` imports only in `pkg/otel`) |
| R3 | Export never blocks reconcile: batch processor, bounded queue (drop on full), export timeout, flush on shutdown | config assertion test + shutdown-flush test with in-memory recorder |
| R4 | One trace per workflow run; root survives reconcile boundaries **and controller restarts** via the ConfigMap-backed run context, without user-object writes | golden-trace test (S1 scenario) asserts one trace ID across two reconciles and a simulated restart (context reloaded from store); fake client asserts zero extra writes |
| R5 | Spans only at existing fork sites; no span per API call | golden-trace test asserts the exact span-name set for the reference app (S2) |
| R6 | No-change periodic reconcile emits zero spans | golden test: reconcile with no state transition → 0 spans |
| R7 | W3C TraceContext propagation incl. cuex external servers | integration test through `externalserver` |
| R8 | All span, event and attribute names come from the registry | `weaver registry check` + `weaver registry live-check` (fail on violation) |
| R9 | No object names on metric labels | label-scan check over registered Prometheus collectors |
| R10 | Attribute values capped (256 chars) | attribute limits set in config; golden test with oversized value |
| R11 | No secrets, parameter values or CUE content on any signal | golden test renders a component with a marker secret value; harness greps exported spans |
| R12 | No extra API-server calls for telemetry | fake-client call counter equal with telemetry on/off |
| R13 | Overhead ≤ 2% at ratio 0.1, ≤ 5% at ratio 1.0 | `make otel-eval` benchmark + benchstat against `.otel/baseline.md` |
| R14 | ≤ 200 spans / ≤ 128 KiB for the reference run (3 components, 10 resources); ≤ 3 spans per additional resource; past 500 resources in a step, readiness collapses to aggregate step events (starting budgets) | harness span/byte counters on the reference and a scaled run |
| R15 | Identical `telemetry` block across charts | chart key-diff check (vela-core vs vela-workflow) |
| R16 | CLI emits nothing unless the user configured it | CLI test: no config → zero network, zero files |
| R17 | Every dispatched resource's terminal outcome (ready/error, with condition message) is visible on its ended `resource.readiness` span; transitions are events, not spans | golden test with a fake resource `Creating → Failed`; asserts one ended span, two events, span status Error |
| R18 | The creation-time traceparent annotation reaches owned downstream controllers; never rewritten on update; ignored after first ready | second unchanged apply performs zero updates (extends R12); terraform-controller test continues the trace during provisioning and emits no run-joined spans after ready |
| R19 | While recording, the run's log lines carry `traceID`/`spanID`; log output is unchanged when telemetry is off | golden test compares captured log output in both modes |

### Semantic conventions

The registry lives at `pkg/semconv/registry/` (`manifest.yaml` depending on
`https://opentelemetry.io/schemas/1.45.0`), with Go constants generated into
`pkg/semconv` by `weaver registry generate` and project Jinja templates.
Attribute keys follow the official naming rules under `kubevela.*`
(`kubevela.app.name`, `kubevela.step.type`), reusing stable official
attributes (`k8s.namespace.name`, `k8s.cluster.name`) by `ref`. Span and
event names are short `domain.action` registry entries (`workflow.run`,
`resource.dispatch`): the `kubevela.*` rule applies to attribute keys, and
R8's live-check enforces both kinds. Object names may appear on spans,
never on metric labels (R9).

## Best practices

Followed: otel-go v1.48.0 pinned everywhere (closing the 1.44/1.46/1.47
drift), spec-default batch processor, `parentbased_traceidratio` sampling,
semconv v1.45.0, stable k8s attributes only, W3C-only propagation, no
deprecated items (bridges, `jaeger`/`ottrace` propagators,
`OTEL_EXPERIMENTAL_CONFIG_FILE`).

Deviations, each with its reason:

1. **`otelconf` is v0.28.0 (pre-1.0).** It is the only implementation of
   declarative config for Go and declarative config is the fixed surface.
   Mitigation: wrapped entirely inside `pkg/otel`; a breaking upgrade
   touches one package.
2. **Tail sampling processor is beta (collector contrib).** Used only in the
   addon's collector config, never in our binaries; labeled beta in the
   addon README.
3. **Logs and OTel metrics are out of scope** despite the Go Logs SDK being
   stable: OTLP log exporters and the klog bridge path are still
   experimental. Declared as vNext dependencies, not silently omitted.

## Performance

Budgets (starting points; phase 3 measures the baseline and this section is
updated with numbers before build):

- **Off**: no exporter, connection or goroutines; benchstat shows no
  significant difference from the pre-change baseline (R1).
- **On**: ≤ 2% added reconcile time at ratio 0.1; ≤ 5% at ratio 1.0 (R13).
- Export is batched and asynchronous: bounded queue dropping on overflow,
  export timeout, shutdown flush with a deadline (R3; v1.48 `Shutdown`
  semantics require one).
- No additional API-server calls and no writes to user objects (R4, R12).
- Attributes are built only when the span is recording; spans exist only at
  existing fork sites (R5).

## Cost

- **Volume**: the no-change periodic reconcile is the volume driver and is
  never traced (R6). Head and tail sampling conflict — a trace dropped at
  the SDK never reaches the collector — so two modes are documented. With
  the addon's tail-sampling tier (its default): head `always_on`; the
  collector keeps every *exported* failed and slow run (`status_code:
  [ERROR]` + `latency`) plus 10% of the rest — retention is bounded only by
  R3's queue, whose drops are surfaced through the SDK's dropped-span
  counter so operators can size it. Without a tail tier:
  head `parentbased_traceidratio` 0.1, and S6 is scoped to that subset. The
  addon documents the snippet and the tail tier's single-replica
  requirement.
- **Budget**: R14's reference-run numbers with bounded linear growth;
  harness-enforced; re-baselined with phase-3 measurements.
- **Attribute cap**: 256 characters (R10). No duplicate of any existing
  Prometheus metric is created.
- **In-cluster**: the addon default is the smallest working topology — a
  single-replica collector Deployment (memory_limiter on; requests
  100m/256Mi, limits 500m/512Mi to start). Costlier: DaemonSet agent tier
  (per-node memory), tail-sampling gateway (`num_traces` in memory,
  default 50k).
- **Switches** (every one independent):

| Switch | Where | Default |
|---|---|---|
| `telemetry.enabled` (master) | each chart's values | `false` |
| `telemetry.traces.enabled` | chart → config file | `false` |
| `telemetry.traces.sampleRatio` | chart → config file | `0.1` (addon's tail-sampling mode sets `1.0`) |
| `telemetry.otlp.endpoint` / `.protocol` | chart → config file | empty / `grpc` |
| `telemetry.otlp.tls.{secretName,insecure}` | chart → config file | TLS on, no secret |
| `telemetry.resourceAttributes` | chart → Downward API env | pod/ns via Downward API |
| `telemetry.config` (full declarative file, overrides all above) | chart → mounted file | empty |
| Per-binary: each Deployment mounts its own config | chart | inherits chart block |
| Feature gate `EnableWorkflowRunTracing` | kubevela + workflow `pkg/features` | `false` (Alpha) |
| CLI: `OTEL_CONFIG_FILE` only, never set implicitly | user env | unset |

The chart block renders a ConfigMap with the declarative config and sets
`OTEL_CONFIG_FILE` on the container; `telemetry.enabled=false` renders
nothing.

## Rollout

### The four repos

| Repo | Change | Done when |
|---|---|---|
| pkg | `pkg/otel` bootstrap; `pkg/semconv` registry + generated constants; `monitor/context` OTel bridge; tracer.go fixes; `hack/otel-eval` harness | `make otel-eval`, `make reviewable`, unit tests pass |
| kubevela | `Setup` in vela-core main + webhooks + CLI; run-root wiring in app controller; feature gate; chart `telemetry` block + helm-doc-gen | same + golden trace passes (R4–R6) |
| workflow | `Setup` in controller main; executor/step span gating; feature gate; chart `telemetry` block | same; reuses pkg harness |
| catalog | rewrite `experimental/addons/opentelemetry-operator` in place: operator chart 0.26.0 → 0.130.0, cert-manager bump, collector + tail-sampling parameters, `Instrumentation` examples, filename typo fix | catalog `make test` + addon semver/marker checks |

### Remaining repos (adopt the pkg bootstrap; order by value)

| Repo | What it needs |
|---|---|
| velaux | `Setup` in apiserver main; HTTP middleware spans; chart telemetry block (browser-side OTel out of scope) |
| kube-trigger | `Setup`; spans at trigger fire/action; chart block |
| oam-dev/cluster-gateway | `Setup`; spans around proxied cluster calls — completes S3 end to end |
| terraform-controller | `Setup`; reconcile spans; extract the creation-time traceparent annotation so Terraform provisioning joins the delivery trace (R18) |
| prism | `Setup`; apiserver handler spans |
| velad | ship the chart `telemetry` block values passthrough |
| charts | mirror the `telemetry` block where charts are duplicated |
| kubevela.github.io | user docs: platform-engineer enablement page + app-team trait page |
| kubevela-core-api, vela-go-definitions | none (generated/types only) |
| skills | document telemetry tools for agents |
| otv | propose archiving (registry lives in pkg; repo is a 2021 placeholder) |
| vector-controller | dormant since 2023; none, or archive |
| cloudshell, cloud-emulators, kubevela-devex | active but untriaged; triage during rollout — cloudshell likely gets `Setup` |

## Proposals beyond the ask

1. **`otel-instrumentation` trait** (in scope as the opt-in path): sets the
   operator `Instrumentation` reference for a component's pods and stamps
   `kubevela.app.*` resource attributes into their telemetry, so app traces
   are *correlated with* the delivery trace — same attributes, span links
   where backends support them — not parented under it: a static
   `TRACEPARENT` env cannot parent runtime requests (it predates them and
   outlives the run), so none is injected (S8).
2. **Exemplars** on `AppReconcileStageDurationHistogram` and step
   histograms, linking existing dashboards to traces without new metrics.
3. **`vela trace <app>`**: CLI deep link from an Application to its latest
   run trace via a backend URL template in the telemetry block.
4. **Flag unification**: add standard `--metrics-bind-address` /
   `--profiling-addr` names with deprecation aliases while option structs
   are open anyway.
5. **Trace IDs on emitted Kubernetes Events**: stamp the active trace ID
   into Events KubeVela already emits (same write), extending S7 to
   `kubectl describe` output.

## Dependencies (vNext)

- **OTel logs**: klog → OTLP bridge once exporters stabilize.
- **OTel metrics**: optional OTLP metrics alongside Prometheus.
- **KEP-2.12 ObservabilityDefinition**: related consumer of these signals,
  not a dependency.
- **Cluster Infrastructure KEP** (`kep-cluster-infrastructure.md`): no
  conflict — cluster-gateway stays the instrumented transport. When it
  lands: `vela-cluster-core` adopts the same bootstrap, the observability
  plane may install this addon's collector, its health gates can query our
  traces, `k8s.cluster.name` takes the registered cluster name, and
  OCM-based dispatchers (KEP-2.4) need R18-equivalent spans.

## Alternatives considered

- **Per-binary exporter flags** (`--otlp-address`-style, as several peers
  do): rejected; declarative config is the fixed surface, and flags would
  add a second one per binary.
- **Event-assembled traces with deterministic trace IDs** (Flux): avoids
  hot paths but breaks standard propagation; rejected as primary.
- **Per-reconcile traces** (Tekton): loses the run-level story (S1) and
  tempts status writes; rejected.
- **Replacing `monitor/context` wholesale**: 50 call sites of churn with no
  additional signal; bridging it is strictly smaller.
- **Registry/bootstrap in a separate repo (otv)**: a tiny module without
  pkg's Kubernetes dependency train, but a new repo and tag-and-bump
  friction while iterating. Instead `pkg/otel` and `pkg/semconv` import
  nothing from client-go/controller-runtime (grep-gated) and are carved
  into a nested Go module — same import paths — when the first repo beyond
  the core three adopts.

## Risks

- `otelconf` v0.x breakage → isolated in `pkg/otel` (deviation 1).
- Run-root coupling to the workflow context store → guarded by the
  golden-trace test (R4).
- Budgets (2%/5%, R14) are pre-measurement → phase 3 baselines before
  build; KEP updated with measured numbers.
- Addon stays experimental after rewrite (owner decision) → promotion
  tracked separately per catalog rules; fluxcd dependency required.

## Unresolved questions

- Linking a CLI-initiated client trace (`vela up`) to the server-side run;
  candidate: the root span records a link to a user-submitted traceparent.
- Whether R13/R14 budgets need per-binary splits after the phase-3 baseline.

## Verified versus asserted

| Claim | Status | Where |
|---|---|---|
| Span sites and call-site counts | Verified | `kubevela/pkg/controller/.../application_controller.go:129,287,778,886,1197`; `workflow/pkg/executor/workflow.go:118,659,933`; `workflow/pkg/generator/generator.go:49,91` |
| OTel version drift 1.44/1.46/1.47 | Verified | `pkg/go.mod:24-26`, `workflow/go.mod:119-124`, `kubevela/go.mod:271-278` |
| tracer.go starts spans, init() provider, klog v1 | Verified | `pkg/cue/cuex/runtime/tracer.go:24-32,51,16` |
| Workflow context store is ConfigMap-backed | Verified | `workflow/pkg/context/context.go:55` (`store *corev1.ConfigMap`) |
| Addon pins (chart 0.26.0, cert-manager 1.11.1) | Verified | `catalog/experimental/addons/opentelemetry-operator/template.cue:19-39` |
| Pinned upstream versions and dates | Verified (live fetches 2026-12-05) | GitHub releases / pkg.go.dev pages of each pinned project (References) |
| `otelconf` does not read `OTEL_CONFIG_FILE` itself | Asserted (pkg.go.dev shows no such API; needs source read) | pkg.go.dev/go.opentelemetry.io/contrib/otelconf |
| Peer-project go.mod versions | Asserted (summarized fetches) | peer repositories' go.mod, default branches |
| Trace state carried in the run context without user-object writes | Asserted (design); proven by R4 in phase 3 | `workflow/pkg/context/` |
| 2%/5% and R14 budgets | Asserted until phase-3 baseline | `.otel/baseline.md` (to be created) |
| Brief's length reference `keps/2.30-kstatus-health/README.md` | Does not exist in repo; the ~3,500-word cap applied directly | `kubevela/design/vela-core/keps/` |

## References

- Declarative configuration and SDK environment variables:
  <https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/>
- Go declarative-config package:
  <https://pkg.go.dev/go.opentelemetry.io/contrib/otelconf>
- Semantic conventions naming rules:
  <https://opentelemetry.io/docs/specs/semconv/general/naming/>; Kubernetes
  attributes:
  <https://opentelemetry.io/docs/specs/semconv/registry/attributes/k8s/>
- Weaver (registry check, live-check, codegen):
  <https://github.com/open-telemetry/weaver>
- Collector tail sampling processor:
  <https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/processor/tailsamplingprocessor/README.md>
- OpenTelemetry Operator (`Instrumentation` CRD, deployment modes):
  <https://github.com/open-telemetry/opentelemetry-operator>
- Peers surveyed: Argo CD, Argo Workflows, Tekton, Flux RFC-0011. Format
  reference: `design/vela-cli/kep-vela-mcp.md`.
