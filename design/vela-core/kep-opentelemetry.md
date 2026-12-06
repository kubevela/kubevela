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
declarative configuration file (`OTEL_CONFIG_FILE`), off by default, and
costing nothing when off. One trace covers one workflow run. A Weaver registry
under a `kubevela.*` namespace defines the vocabulary, and Go constants are
generated from it. Application teams get telemetry for their own workloads
through an opt-in trait that drives the OpenTelemetry Operator, without
writing OTel configuration. Existing Prometheus metrics, dashboards and log
formats are untouched.

## Motivation

Today a stuck Application means grepping vela-core logs; a slow deploy means
reading an aggregate histogram that names no application and no stage; a
transient 03:00 failure leaves no evidence. The user stories this KEP serves,
referenced as S1–S8 throughout:

- **S1** — find where a workflow run is stuck in one lookup: which step, and
  whether the time sits in work, suspend or backoff.
- **S2** — split one slow delivery into its stages, per application, and name
  the stage that regressed between versions.
- **S3** — tell whether slowness is KubeVela's or a managed cluster's, per
  destination cluster.
- **S4** — see every cuex external provider call a render makes, with its
  latency.
- **S5** — know whether each dispatched resource was created, errored or
  became ready, and how long the underlying provider (a cloud controller such
  as ACK, Crossplane, Config Connector, or our terraform-controller) took to
  materialize it.
- **S6** — keep full traces of failed and slow runs for post-incident
  analysis, while never paying for the no-change reconciles that dominate
  volume.
- **S7** — correlate logs, Kubernetes events, traces and the Application
  revision into one support timeline.
- **S8** — application teams get telemetry for their own workloads without
  writing OTel configuration.

KubeVela has 50 ready-made span sites — the `monitor/context` Fork/Commit
calls — waiting to be connected.

### Goals

- One SDK bootstrap in `pkg`, used by vela-core, its webhooks, the vela CLI,
  and the workflow controller; other repos adopt it on their own schedule.
- Off by default; zero overhead when off; bounded, non-blocking export when on.
- One trace per workflow run, stages and steps as child spans, W3C context
  propagation end to end (including cuex external providers).
- A versioned `kubevela.*` vocabulary (Weaver registry in `pkg`), with CI
  validation and generated constants.
- The same `telemetry` Helm values block in every chart.
- An opt-in path for user workloads via the refreshed
  `opentelemetry-operator` addon and a new trait.

### Non-Goals

- Replacing Prometheus metrics or changing any metric name, label or
  dashboard (additive only).
- OTel metrics and logs signals from our binaries (stated vNext dependencies,
  below).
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
  UP -->|app traces, TRACEPARENT| COL
```

### One implementation in pkg

`pkg/otel/bootstrap` exposes `Setup(ctx, Options{ServiceName, Version})
(Shutdown, error)`. If `OTEL_CONFIG_FILE` is unset or empty, `Setup` returns
a no-op shutdown and constructs nothing: no exporter, no connection, no
goroutines. Otherwise it parses the file with
`go.opentelemetry.io/contrib/otelconf` (`ParseYAML` + `NewSDK`), installs the
tracer provider and the W3C `TraceContext` propagator globally, and returns a
shutdown that flushes with a deadline. `otelconf` does not read the env var
itself; our bootstrap does, which also lets us honor the spec rule that a set
`OTEL_CONFIG_FILE` makes other SDK env vars ignored. The fragile
`init()`-installed provider in `pkg/cue/cuex/runtime/tracer.go` is removed
(behavior when off is unchanged: no provider means the API's built-in no-op),
and its klog v1 import is fixed in passing.

No other repo may configure the OTel SDK. Binaries call `Setup` in `main`,
nothing else.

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
root's span context is carried in the workflow run's existing internal
context store — system-owned state, never the user's Application object
(Tekton persists span context into user-visible `status` and documents the
extra etcd writes; we explicitly do not). Each reconcile's stage spans attach
under the restored run context. The periodic reconciles that change nothing
never start spans at all: span creation is gated on the executor advancing
state. Spans are created only at the existing fork points by teaching
`monitor/context` Fork/Commit to open and close OTel spans when a recording
tracer is installed — the 31 kubevela and 19 workflow call sites get spans
without rewriting call sites, and tags become attributes only when
`span.IsRecording()`.

cuex external provider calls reuse the existing `TraceHeaderPropagator`
inject/extract pair (`provider.go:348`, `externalserver/server.go:43`), so
provider latency appears as child spans (S4). Webhook spans wrap the
admission handlers. The CLI participates only as a trace *initiator*: when a
user has configured telemetry for the CLI, `vela up` starts a span and its
context propagates into annotations is **not** done — instead the CLI records
its own client-side trace; linking CLI traces to server runs is listed under
Unresolved questions.

### Definitions and managed resources

Two layers below the workflow need visibility, because that is where most
"what actually happened?" questions land.

**X-definitions.** Every ComponentDefinition, TraitDefinition,
PolicyDefinition and WorkflowStepDefinition evaluation gets a
`definition.render` span (child of parse/render) carrying
`kubevela.definition.name`, `.kind` and `.revision`. A slow or failing
render then names the definition responsible, not just "rendering was slow"
— this is where template errors and cuex provider fan-out (S4) become
attributable to a specific definition.

**Dispatched resources and their providers.** KubeVela dispatches resources
that other controllers reconcile asynchronously — cloud-resource CRs
(Crossplane claims, ACK and Config Connector resources,
terraform-controller `Configuration`s) as much as Deployments. KubeVela
cannot instrument third-party controllers, but it already watches the
status of everything it dispatched. Each dispatched resource therefore gets
a `resource.readiness` span: started at dispatch, ended when the resource
reports ready or failed, with span status taken from the terminal condition
and the condition message attached as a span event. Attributes:
`kubevela.resource.kind` (GVK), `kubevela.resource.name`,
`k8s.cluster.name`. That answers "was it created, did it error, how long
did the provider take" from KubeVela's vantage for any provider, uniformly.
State transitions observed while waiting (e.g. a Crossplane claim's
`Creating` → `Available`) are span events, not extra spans, so the per-run
budget (R14) holds; after the run finishes, steady-state health stays in
metrics and events, never traces (R6's rule).

**Lifecycle edges.** Three flows that generate a disproportionate share of
support questions are explicitly in scope. *Deletion*: an Application stuck
terminating gets the same treatment as delivery — the finalizer path
(`handleFinalizers`, `application_controller.go:886`) and resource-tracker GC
are spans, and a resource that will not delete shows up as a
`resource.readiness` span that never reaches its terminal state, with the
blocking condition as an event. *Operator actions*: suspend, resume and
terminate (CLI or UI) appear as events on the run's root span, so "who
resumed it, and when" sits on the same timeline as the steps. *Addons*:
`vela addon enable` materializes an Application in `vela-system`, so addon
installs and upgrades inherit run tracing with no extra work — a failing
addon install is debugged like any other delivery.

**Joining traces across controllers we own.** Dispatched resources are
manifests KubeVela writes anyway, so dispatch stamps a
`telemetry.kubevela.io/traceparent` annotation in the same apply — zero
additional writes (R12 unaffected). Third-party controllers ignore it;
controllers in our own rollout table (terraform-controller first,
cluster-gateway for multi-cluster hops) extract it and continue the trace,
so a Terraform provisioning appears *inside* the delivery trace rather than
beside it. The annotation is only added when telemetry is enabled and is
dropped from diff comparison the same way other `*.kubevela.io`
bookkeeping annotations are.

### Requirements and their proving checks

The phase-3 harness (`pkg/hack/otel-eval`, `make otel-eval`) implements
exactly these checks; each must fail before the build phase starts.

| # | Requirement | Check that proves it |
|---|---|---|
| R1 | Off by default: no exporter, no goroutines, no measurable overhead | off-switch test (goroutine + connection count); benchstat vs pre-change baseline shows no significant difference |
| R2 | Configuration only via `OTEL_CONFIG_FILE` | unit test: env unset → no-op; set → SDK built from file; no other config path exists (grep gate: `otel/sdk` imports only in `pkg/otel`) |
| R3 | Export never blocks reconcile: batch processor, bounded queue (drop on full), export timeout, flush on shutdown | config assertion test + shutdown-flush test with in-memory recorder |
| R4 | One trace per workflow run; root survives reconcile boundaries **and controller restarts** without user-object writes | golden-trace test (S1 scenario) asserts single trace ID across two reconciles and across a simulated restart (run context reloaded from store); fake client asserts zero extra writes |
| R5 | Spans only at existing fork sites; no span per API call | golden-trace test asserts the exact span-name set for a reference app (S2) |
| R6 | No-change periodic reconcile emits zero spans | golden test: reconcile with no state transition → 0 spans |
| R7 | W3C TraceContext propagation incl. cuex external servers | integration test through `externalserver` |
| R8 | All attribute/span names come from the registry | `weaver registry check` + `weaver registry live-check` (fail on violation) |
| R9 | No object names on metric labels | label-scan check over registered Prometheus collectors |
| R10 | Attribute values capped (256 chars) | attribute limits set in config; golden test with oversized value |
| R11 | No secrets, parameter values or CUE content on any signal | golden test renders a component with a marker secret value; harness greps exported spans |
| R12 | No extra API-server calls for telemetry | fake-client call counter equal with telemetry on/off |
| R13 | Overhead ≤ 2% default, ≤ 5% at ratio 1.0 | `make otel-eval` benchmark + benchstat against `.otel/baseline.md` |
| R14 | ≤ 200 spans and ≤ 128 KiB exported per workflow run (starting budget) | harness span/byte counter on the reference run |
| R15 | Identical `telemetry` block across charts | chart key-diff check (vela-core vs vela-workflow) |
| R16 | CLI emits nothing unless the user configured it | CLI test: no config → zero network, zero files |
| R17 | Every dispatched resource's terminal outcome (ready/error, with condition message) is visible on its `resource.readiness` span; state transitions are events, not spans | golden test with a fake resource that goes `Creating → Failed`; asserts one span, two events, span status Error |
| R18 | Trace context reaches owned downstream controllers via the dispatch-time annotation with zero extra writes | fake-client write counter unchanged (extends R12); terraform-controller integration test continues the trace |

### Semantic conventions

The registry lives at `pkg/semconv/registry/` (`manifest.yaml` depending on
`https://opentelemetry.io/schemas/1.45.0`), with Go constants generated into
`pkg/semconv` by `weaver registry generate` and project Jinja templates.
Names follow the official naming rules under `kubevela.*` (e.g.
`kubevela.app.name`, `kubevela.step.type`, `kubevela.cluster.dispatch.mode`),
reusing stable official attributes (`k8s.namespace.name`, `k8s.cluster.name`)
by `ref`. Object names may appear on spans, never on metric labels (R9).

## Best practices

Followed — the commitments this KEP is reviewed against: pinned otel-go v1.48.0 everywhere
(closing today's 1.44/1.46/1.47 drift), spec-default batch processor,
`parentbased_traceidratio` sampling, semconv v1.45.0, stable k8s attributes
only, W3C-only propagation, deprecated items (bridges, `jaeger`/`ottrace`
propagators, `OTEL_EXPERIMENTAL_CONFIG_FILE`) unused.

Deviations, each with its reason:

1. **`otelconf` is v0.28.0 (pre-1.0).** It is the only implementation of
   declarative config for Go and the brief fixes declarative config as the
   sole surface. Mitigation: it is wrapped entirely inside `pkg/otel`; no
   other repo imports it, so a breaking upgrade touches one package.
2. **Tail sampling processor is beta (collector contrib).** Used only in the
   addon's optional collector config, never in our binaries; documented as
   beta in the addon README.
3. **Logs and OTel metrics are out of scope** despite the Go Logs SDK being
   stable: OTLP log exporters and the klog bridge path are still
   experimental. Declared as vNext dependencies, not silently omitted.

## Performance

Budgets (starting points; phase 3 measures the baseline and this section is
updated with numbers before build):

- **Off**: no exporter, no connection, no extra goroutines; benchstat shows
  no statistically significant difference from the pre-change baseline (R1).
- **On, defaults** (ratio 0.1): ≤ 2% added reconcile time. **On, ratio
  1.0**: ≤ 5% (R13).
- Export is batched and asynchronous with a bounded queue that drops on
  overflow and an export timeout; shutdown flushes with a deadline (R3;
  v1.48 `Shutdown` semantics require the deadline).
- No additional API-server calls and no writes to user objects (R4, R12).
- Attributes are built only when the span is recording; spans exist only at
  existing fork sites (R5).

## Cost

- **Volume**: the no-change periodic reconcile is the volume driver and is
  never traced (R6). Proposed default sampling for delivery runs:
  `parentbased_traceidratio` with **ratio 0.1**. Failed and slow runs are
  kept at the collector with tail sampling (`status_code: [ERROR]` +
  `latency` policies); the addon documents the exact snippet, including the
  single-replica requirement of that tier.
- **Budget**: ≤ 200 spans and ≤ 128 KiB exported per workflow run (R14).
  The harness fails when exceeded; numbers re-baselined in phase 3.
- **Attribute cap**: 256 characters (R10). No duplicate of any existing
  Prometheus metric is created.
- **In-cluster**: the addon's default collector is the smallest working
  topology — a single-replica Deployment (memory_limiter on, requests
  100m/256Mi, limits 500m/512Mi as the starting point). Larger options and
  their costs: DaemonSet agent tier (per-node memory), tail-sampling gateway
  (holds `num_traces` in memory, default 50k).
- **Switches** (every one independent):

| Switch | Where | Default |
|---|---|---|
| `telemetry.enabled` (master) | each chart's values | `false` |
| `telemetry.traces.enabled` | chart → config file | `false` |
| `telemetry.traces.sampleRatio` | chart → config file | `0.1` |
| `telemetry.otlp.endpoint` / `.protocol` | chart → config file | empty / `grpc` |
| `telemetry.otlp.tls.{secretName,insecure}` | chart → config file | TLS on, no secret |
| `telemetry.resourceAttributes` | chart → Downward API env | pod/ns via Downward API |
| `telemetry.config` (full declarative file, overrides all above) | chart → mounted file | empty |
| Per-binary: each Deployment mounts its own config | chart | inherits chart block |
| Feature gate `EnableWorkflowRunTracing` | kubevela + workflow `pkg/features` | `false` (Alpha) |
| CLI: `OTEL_CONFIG_FILE` only, never set implicitly | user env | unset |

The chart block renders a ConfigMap holding the declarative config and sets
`OTEL_CONFIG_FILE` on the container; `telemetry.enabled=false` renders
nothing at all.

## Rollout

### The four repos

| Repo | Change | Done when |
|---|---|---|
| pkg | `pkg/otel` bootstrap; `pkg/semconv` registry + generated constants; `monitor/context` OTel bridge; tracer.go fixes; `hack/otel-eval` harness | `make otel-eval`, `make reviewable`, unit tests pass |
| kubevela | `Setup` in vela-core main + webhooks + CLI; run-root wiring in app controller; feature gate; chart `telemetry` block + helm-doc-gen | same + golden trace passes (R4–R6) |
| workflow | `Setup` in controller main; executor/step span gating; feature gate; chart `telemetry` block | same; reuses pkg harness |
| catalog | rewrite `experimental/addons/opentelemetry-operator` in place: operator chart 0.26.0 → 0.130.0, cert-manager bump, collector + tail-sampling parameters, `Instrumentation` examples, fix `opentelemetry-instumentation.cue` typo | catalog `make test` + addon semver/marker checks |

### Remaining repos (adopt the pkg bootstrap; order by value)

| Repo | What it needs |
|---|---|
| velaux | `Setup` in apiserver main; HTTP middleware spans; chart telemetry block (browser-side OTel out of scope) |
| kube-trigger | `Setup`; spans at trigger fire/action; chart block |
| oam-dev/cluster-gateway | `Setup`; spans around proxied cluster calls — completes S3 end to end |
| terraform-controller | `Setup`; reconcile spans; extract the dispatch-time traceparent annotation so Terraform provisioning joins the delivery trace (R18) |
| prism | `Setup`; apiserver handler spans |
| velad | ship the chart `telemetry` block values passthrough |
| charts | mirror the `telemetry` block where charts are duplicated |
| kubevela.github.io | user docs: platform-engineer enablement page + app-team trait page |
| kubevela-core-api, vela-go-definitions | none (generated/types only) |
| skills | document telemetry tools for agents |
| otv | propose archiving (registry lives in pkg; repo is a 2021 placeholder) |
| vector-controller | dormant since 2023; none, or archive |
| cloudshell, cloud-emulators, kubevela-devex | active but untriaged in the brief; triage during rollout — cloudshell likely gets `Setup` |

## Proposals beyond the ask

1. **`otel-instrumentation` trait** (in scope as the opt-in path, Q3): sets
   the operator `Instrumentation` reference and injects
   `TRACEPARENT`/`TRACESTATE` env into that component's pods, nesting app
   runtime traces under the delivery trace (S8).
2. **Exemplars** on `AppReconcileStageDurationHistogram` and step
   histograms, linking existing dashboards to traces without new metrics.
3. **`vela trace <app>`**: CLI deep link from an Application to its latest
   run trace via a backend URL template in the telemetry block.
4. **Flag unification**: add standard `--metrics-bind-address` /
   `--profiling-addr` names with deprecation aliases while option structs
   are open anyway.
5. **Trace IDs on emitted Kubernetes Events**: stamp the active trace ID
   into the Events KubeVela already emits (same write), extending the
   logs↔trace correlation of S7 to `kubectl describe` output.

## Dependencies (vNext)

- **OTel logs**: klog → OTLP bridge once exporters leave experimental.
- **OTel metrics**: optional OTLP metrics alongside Prometheus.
- **KEP-2.12 ObservabilityDefinition**: related consumer of these signals,
  not a dependency of this KEP.

## Alternatives considered

- **Per-binary exporter flags** (`--otlp-address`-style, as several peers
  do): rejected; declarative config is fixed by prior decision, and flags
  would add a second config surface per binary.
- **Flux's event-assembled traces with deterministic trace IDs**: avoids hot
  paths but breaks standard propagation and tooling; rejected as primary.
- **Per-reconcile traces** (Tekton): loses the run-level story users ask
  about (S1) and tempts status writes; rejected.
- **Replacing `monitor/context` wholesale**: 50 call sites of churn with no
  additional signal; bridging it is strictly smaller.
- **Registry/bootstrap in a separate repo (otv)**: a tiny module outer repos
  could import without pkg's Kubernetes dependency train — but a new repo to
  maintain and tag-and-bump friction while iterating. Instead: `pkg/otel`
  and `pkg/semconv` import nothing from client-go/controller-runtime
  (grep-gated in the harness) and are carved into a nested Go module, same
  import paths, when the first repo outside the core three adopts.

## Risks

- `otelconf` v0.x breakage → isolated in `pkg/otel` (deviation 1).
- Run-root context store coupling to workflow internals → covered by the
  golden-trace test on every change (R4).
- Budget numbers (2%/5%, 200 spans/128 KiB) are pre-measurement → phase 3
  baselines before build; KEP updated with measured numbers.
- Addon stays experimental after rewrite (owner decision) → promotion
  tracked separately per catalog rules; users must enable fluxcd dependency.

## Verified versus asserted

| Claim | Status | Where |
|---|---|---|
| Span sites and call-site counts | Verified | `kubevela/pkg/controller/.../application_controller.go:129,287,778,886,1197`; `workflow/pkg/executor/workflow.go:118,659,933`; `workflow/pkg/generator/generator.go:49,91` |
| OTel version drift 1.44/1.46/1.47 | Verified | `pkg/go.mod:24-26`, `workflow/go.mod:119-124`, `kubevela/go.mod:271-278` |
| tracer.go starts spans, init() provider, klog v1 | Verified | `pkg/cue/cuex/runtime/tracer.go:24-32,51,16` |
| Addon pins (chart 0.26.0, cert-manager 1.11.1) | Verified | `catalog/experimental/addons/opentelemetry-operator/template.cue:19-39` |
| Pinned upstream versions and dates | Verified (live fetches 2026-12-05) | GitHub releases / pkg.go.dev pages of each pinned project (References) |
| `otelconf` does not read `OTEL_CONFIG_FILE` itself | Asserted (pkg.go.dev shows no such API; needs source read) | pkg.go.dev/go.opentelemetry.io/contrib/otelconf |
| Peer-project go.mod versions | Asserted (summarized fetches) | peer repositories’ go.mod, default branches |
| Workflow run context can carry span context without user-object writes | Asserted (design); proven by R4 in phase 3 | `workflow/pkg/...` context store |
| 2%/5%, 200-span/128 KiB budgets | Asserted until phase-3 baseline | `.otel/baseline.md` (to be created) |
| Brief's length reference `keps/2.30-kstatus-health/README.md` | Does not exist in repo; the ~3,500-word cap applied directly | `kubevela/design/vela-core/keps/` |

## References

- Declarative configuration and SDK environment variables:
  <https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/>
- Go declarative-config package:
  <https://pkg.go.dev/go.opentelemetry.io/contrib/otelconf>
- Semantic conventions and naming rules:
  <https://opentelemetry.io/docs/specs/semconv/general/naming/>;
  Kubernetes attributes:
  <https://opentelemetry.io/docs/specs/semconv/registry/attributes/k8s/>
- Weaver (registry check, live-check, codegen):
  <https://github.com/open-telemetry/weaver>
- Collector tail sampling processor:
  <https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/processor/tailsamplingprocessor/README.md>
- OpenTelemetry Operator (`Instrumentation` CRD, deployment modes):
  <https://github.com/open-telemetry/opentelemetry-operator>
- Peer implementations surveyed: Argo CD observability, Argo Workflows
  tracing, Tekton pipeline tracing, Flux RFC-0011.
- Format reference: `design/vela-cli/kep-vela-mcp.md`.
