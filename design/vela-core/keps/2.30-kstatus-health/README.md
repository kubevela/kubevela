# KEP-2.30: Opt-in kstatus Health for Definitions and Crates

**Status:** Implemented (1.12)
**Parent:** [vNext Roadmap](../README.md)

A definition can ask KubeVela to judge the health of what it renders with
[kstatus](https://github.com/kubernetes-sigs/cli-utils/tree/master/pkg/kstatus), the
readiness rules `kubectl` and Flux use, instead of (or as well as) a hand-written CUE
`healthPolicy`. It is opt-in per definition, so nothing changes until a definition asks.
Crates ([KEP-2.20](../2.20-crate-versioning/README.md)) build on it to gate definitions on
their auxiliary resources, the readiness rule [KEP-2.13](../2.13-addons/README.md) already
calls for.

| Layer | Artefact | Author | What it does |
|---|---|---|---|
| Definition | `kstatus` block in `healthPolicy` | Definition author | Turns kstatus on for the definition's `output` and `outputs`, optionally strict, with exclusions |
| `k8s-objects` | `kstatus` parameter | Application author | Passes the same block through for arbitrary objects |
| Crate | `kstatus` in `_crate.cue` / `v<N>/_version.cue`, `+kstatus=exclude` marker | Crate author | Auxiliary tiers wait on kstatus by default; authors tune or exclude |
| Application | `Ready` condition | Controller | Follows the Application's health, so kstatus can read a wrapped Application |

## Motivation

Health in KubeVela is whatever the definition's `healthPolicy` says. A definition with no
policy is healthy as soon as its objects are applied, and that is most of them.
`k8s-objects`, which wraps arbitrary objects, has no policy at all.

That bites in three places today:

- **Workflows advance too early.** A step waiting on a component waits on its health. A
  Deployment stuck rolling out, a Job that failed, a custom resource reporting `Ready=False`
  all read healthy, and the next step runs against something that is not there.
- **Inline addon crates.** An addon's inline crate is a `k8s-objects` component holding
  the crate's own Application. It is healthy the moment that Application is applied, so an
  addon reports installed before its definitions exist. `type: crate` avoids this with a
  hand-written policy that reads the Application's status; `k8s-objects` cannot.
- **Crate auxiliary tiers.** A crate's XRDs and Compositions are applied as `k8s-objects`
  tiers that "report healthy as soon as they are applied: the next tier never waits". KEP-2.13
  specifies the opposite: auxiliary resources are gated on kstatus readiness before the
  line's definitions apply.

Writing a correct `healthPolicy` per kind does not scale. kstatus already encodes the rules
for the built-in kinds and the conventions custom resources follow, and it is what operators
already see from `kubectl rollout status` and Flux.

### Goals

- A definition opts into kstatus health with one block, statically or from a parameter.
- Nothing changes for a definition that does not opt in.
- Strict mode for resources that are known to report readiness.
- Exclusions by output name or by object identity.
- `k8s-objects` exposes the same switch as a parameter.
- Crates gate definitions on auxiliary readiness by default, with per-tier and
  per-resource control.
- A KubeVela `Application` becomes readable by kstatus.

### Non-Goals

- Replacing `healthPolicy`. kstatus is ANDed with it, never instead of it.
- The resource tree's verdicts (`CheckResourceStatus` in the query provider, `vela status --tree`).
  The tree only displays health and reads kstatus itself, without strict, for every kind it
  has no rules of its own for; reusing a definition's kstatus results there is a follow-up.
- Changing kstatus. Its rules are taken as they are, with strict mode as the one local
  tightening.

## Mental Model

```
            healthPolicy (as today)          kstatus block (new, opt-in)
                   │                                    │
            isHealth: <CUE>              every non-excluded output: Compute()
                   │                                    │
                   └───────────── AND ──────────────────┘
                                   │
                         component healthy
```

The block lives inside `healthPolicy` because that is where health is already evaluated,
with `parameter` and the live `output`/`outputs` objects in scope. So it can be a constant
or follow a parameter, and it needs no API change.

## The `kstatus` Block

```cue
// inside a definition's healthPolicy
kstatus: {
	enabled: true      // required to switch on; default false
	strict:  false     // default false
	exclude: [         // optional
		{output: "cfg"},
		{group: "apiextensions.crossplane.io", kind: "Composition", name: "s3-bucket"},
	]
}
isHealth: context.output.status.readyReplicas > 0   // optional; ANDed
```

| Field | Default | Meaning |
|---|---|---|
| `enabled` | `false` | Must be `true` to switch kstatus on. A block that sets only `strict` does not. |
| `strict` | `false` | Require positive evidence of readiness for kinds kstatus has no rules for. See [Strict Mode](#strict-mode). |
| `exclude` | `[]` | Objects not checked. An entry matches when every field it sets matches: `output` (the output name; the main output is `output`), and the object's `group`, `kind` and `name`. An entry that sets nothing is an error. |

The same block in a crate's `_crate.cue` or `v<N>/_version.cue` is on by default and takes no `exclude`; objects are left out with the `+kstatus=exclude` marker instead (see [Crates](#crates)). The parse error and the `enabled` usage text both say so.

### Rules

| Case | Result |
|---|---|
| No block, or `enabled: false` | Exactly today's evaluation, including the error for a policy with no `isHealth`. |
| `enabled: true`, no `isHealth` | kstatus decides. (Today a policy without `isHealth` is an evaluation error, so no working definition is affected.) |
| `enabled: true` and `isHealth` | Healthy only if both are. |
| Status mapping | `Current` is healthy. `InProgress`, `Failed`, `Terminating`, `NotFound` and `Unknown` are not. |
| An object kstatus cannot evaluate | Unhealthy, with the error as the message. Never a reconcile failure. |
| Message | `<output> (<Kind>/<name>): <kstatus message>` for the first unhealthy output, unless `customStatus` sets one; just `<output>:` when the object has no kind or name. |
| Exposed to status | Results are available as `context.status.kstatus.output` and `context.status.kstatus.outputs.<name>` (`status`, `message`) to `customStatus` and `details`, from the nearest level of the chain whose block is enabled. An excluded output is left out. |
| When it is read | Before `details`, so a block can read `parameter` and the outputs but not `context.status`. |
| An unknown key, `kstatus: true`, or an empty `exclude` entry | Unhealthy with a message naming the problem. The component and trait definition webhooks also refuse a block written as a literal (at the top of the policy or inside an `if`); a block built from a parameter is checked when it is evaluated. A typo must not silently mean off. |

There is one spelling. `kstatus: true` is not accepted as a shorthand.

### Inheritance

The block belongs to one level of a definition chain, exactly as `isHealth` does. A level's
health is its own `isHealth` AND, when its block is enabled, kstatus over the outputs. The
existing chain rules then apply unchanged: a child that inherits its parent's health keeps
the parent's kstatus check, and a child that replaces it brings its own block or none.

### Cost

None in API calls. Health evaluation already fetches the live `output` and `outputs` objects
into the template context; kstatus reads those.

## How kstatus Decides

kstatus checks, in order:

1. **Being deleted**: `Terminating`.
2. **Generation not observed**: `status.observedGeneration` present and behind
   `metadata.generation` gives `InProgress`. When the field is absent the check is skipped.
3. **`Reconciling=True`** gives `InProgress`; **`Stalled=True`** gives `Failed`.
4. **Built-in kinds** use their own rules: Deployment, StatefulSet, DaemonSet, ReplicaSet,
   Pod, Job, PersistentVolumeClaim, Service, PodDisruptionBudget, CustomResourceDefinition.
   ConfigMap, Secret and CronJob are always ready.
5. **A `Ready` condition**: `True` gives `Current`; `False` or `Unknown` gives `InProgress`.
6. **Otherwise `Current`** ("Resource is current").

KubeVela adds one rule after kstatus's: an object carrying an `Established` condition, such as
a Crossplane `CompositeResourceDefinition`, is `InProgress` until that condition is `True`, in
both modes (the signal kstatus already reads for a CRD).

Step 6 is the important one. kstatus calls anything it cannot read healthy. That matches
KEP-2.13's rule that a resource exposing no readiness conditions is ready once accepted, and
it is right for resources that never report status. It is wrong for a custom resource whose
controller has not written status yet: before the first reconcile there is no
`observedGeneration` and no `Ready`, so a resource created a moment ago reads healthy.

### Strict Mode

For kinds without built-in rules (step 4), strict mode accepts only positive evidence. It
applies only where kstatus reached step 5 or 6 and said `Current`, so a resource that is
terminating, behind on its generation, reconciling or stalled has already been judged by steps
1 to 3 and strict never calls it healthy:

| Evidence | Strict result |
|---|---|
| `Ready=True` | Healthy |
| `Established=True` | Healthy |
| `observedGeneration == generation`, no `Reconciling` or `Stalled` | Healthy |
| Anything kstatus would have reached at step 6 | Unhealthy: `InProgress`, "no readiness signal yet" |

Built-in kinds are judged by their own rules either way. Strict is decided before calling
kstatus, using its `GetLegacyConditionsFn` to recognise built-in kinds, not by matching
message text.

Strict is for resources known to report readiness. Resources that never will belong in
`exclude`. That includes plain kinds kstatus has no rules for, such as `ServiceAccount`,
`Role` or `Namespace`: they carry no status, so strict never calls them ready.

## `k8s-objects`

```cue
parameter: {
	objects: [...{}]
	kstatus?: {
		enabled: *false | bool
		strict:  *false | bool
		exclude?: [...{output?: string, group?: string, kind?: string, name?: string}]
	}
}
status: healthPolicy: #"""
	isHealth: true
	if parameter.kstatus != _|_ {
		kstatus: parameter.kstatus
	}
	"""#
```

The health policy sees the parameters as the user supplied them, without the template's
defaults, so the policy guards the reference. The block's own defaults (`strict: false`,
`exclude: []`) are applied when it is decoded, so `kstatus: {enabled: true}` is enough.
`isHealth: true` keeps the component healthy once applied when the parameter is absent:
a policy with neither `isHealth` nor an enabled block fails evaluation. `exclude` is
optional rather than defaulted to `[]`, since CUE's OpenAPI export keeps a defaulted list
required and a generated form would demand it.

```yaml
components:
  - name: infra
    type: k8s-objects
    properties:
      kstatus: {enabled: true, strict: true}
      objects: [ ... ]
```

Output names for `k8s-objects` are list positions (`objects-1`, `objects-2`), which move when
the list changes, so exclusions there should match on `group`/`kind`/`name`.

## The Application `Ready` Condition

kstatus could not judge a KubeVela `Application`. It already carried a `Ready` condition,
but that condition meant "the last reconcile succeeded": it was set `True` at the end of
every successful reconcile, including one that settled on `unhealthy`, set `False` only by
a reconcile error or a deletion in progress, and left alone while the workflow ran. The
other conditions are typed `Parsed`, `Revision`, `Policy`, `Render` and `WorkflowFinished`
(`condition.ReadyCondition(name)` uses the name as the type). So kstatus read a stale or
reconcile-only `Ready=True` and reported `Current` as soon as `observedGeneration` caught
up, whatever the Application's health.

`Ready` now follows health:

| Application | `Ready` | Reason | Message |
|---|---|---|---|
| `status.status: running` and every service healthy | `True` | `ReconcileSuccess` | |
| A service not healthy | `False` | The phase, capitalised (`Unhealthy`, `RunningWorkflow`, ...) | `<component>: <its message>`, or `<component>: not healthy` |
| Any other phase | `False` | The phase, capitalised | |
| A reconcile error | `False` | `ReconcileError` | The error (unchanged) |
| Deletion or garbage collection in progress | `False` | `Deleting` | What it waits for (unchanged) |

It is set wherever a reconcile settles on a phase, and every status write carries one: a
write with no `Ready` yet, or with a `Ready=True` from a running phase it has left (the
revision bookkeeping while rendering), takes its phase's. So a reader never sees a
caught-up `observedGeneration` beside a missing or stale `Ready`.

The change of meaning is deliberate: a tool that waits on `Ready` (Flux, `kubectl wait
--for=condition=Ready`) now waits for a healthy Application, not a reconciled one. An
unhealthy Application that was `Ready=True` becomes `Ready=False`, and so does one whose
workflow is running again after a spec change.

## Crates

Crates adopt kstatus where they already emit `k8s-objects`. In the October draft these were
"modules" (`_module.cue`); they are crates now, with the crate-wide tier described by
`_crate.cue` and each API line by `v<N>/_version.cue`. The tier semantics carry over
unchanged.

| Where | Default | Control |
|---|---|---|
| Crate-wide auxiliary tier (`auxiliary/`, and its hub and runtime halves when placement splits it) | **On**, non-strict | A `kstatus` block in `_crate.cue`; `+kstatus=exclude` per object |
| A line's auxiliary tier (`v<N>/auxiliary/`, split the same way) | **On**, non-strict | A `kstatus` block in `v<N>/_version.cue`; `+kstatus=exclude` per object |
| A line's definitions tier | Off: healthy once applied | None |
| Inline crate wrapper in an addon | On, strict | None |
| `type: crate` | Unchanged (`crate.cue`'s policy) | May reduce to the block now Applications expose `Ready` |
| Published definition modules (`module.yaml`, a line's `source`) | Not applicable | They carry definitions only, which install in the line's definitions tier |

```cue
// v1/_version.cue
apiVersion: "v1"
kstatus: strict: true // wait for Ready=True from the line's custom resources
```

The tier block holds `enabled` (default `true` here) and `strict` (default `false`). It has
no `exclude`: objects are left out by marking them, and a block that sets `exclude`, an
unknown key, or `kstatus: true` fails the crate's parse, naming the file. The renderer
writes the block into the tier's `k8s-objects` properties, with an `exclude` entry by
`group`/`kind`/`name` for each marked object that tier holds; `enabled: false` writes no
block, so the tier is healthy once applied.

On by default is not a breaking change: crates are new in this release line. It is the
readiness gate KEP-2.13 specifies, and it changes install order in the intended way: a
line's definitions wait for its auxiliary resources. A crate whose XRD never becomes
established now holds its definitions back with a message, rather than installing
definitions that cannot work.

The definitions tier stays healthy once applied: a definition has no status of its own to
wait for, and what it needs is already gated by the tier beneath it.

The inline wrapper is strict because an Application is a kind kstatus has no rules for:
without strict, the crate's Application would read ready the moment it exists, before its
first reconcile. It relies on the `Ready` condition above. A `type: crate` component keeps
its hand-written policy.

### Per-Object Markers

Crate authors mark an auxiliary object in its own file, following KubeVela's existing
comment-marker convention (`+usage=`, `+short`, `+immutable`, and `+sensitive` in
[KEP-2.18](../2.18-config-crds/README.md)):

```yaml
# auxiliary/compositions.yaml
# +kstatus=exclude
apiVersion: apiextensions.crossplane.io/v1
kind: Composition
metadata: {name: s3-bucket}
---
apiVersion: apiextensions.crossplane.io/v1
kind: CompositeResourceDefinition      # no marker: checked
```

```cue
// auxiliary/policy.cue
// +kstatus=exclude
apiVersion: "iam.aws.upbound.io/v1beta1"
kind:       "Policy"
```

The marker is a comment line of its own among the comments before the first line of
content: of each YAML document (documents split on `---`), or of a CUE file. A marker
after content (a trailing comment on a field) is not read. Files under `auxiliary/hub/`
are marked the same way. Only `+kstatus=exclude` is defined; a per-object
`+kstatus=strict` waits for a crate that needs it.

DefKit crates are covered as they stand: DefKit compiles a crate's definitions from Go, but
auxiliary objects are files under `auxiliary/` in every crate, so they carry the marker in
the file. `vela crate init` writes a README that documents the block and the marker.

## Rejected Alternatives

**A `@kstatus()` CUE field attribute on `output` / `outputs`.** Readable from Go, and
natural for a definition author. Rejected because it cannot follow a parameter: with
cue v0.14.1, an attribute inside a disabled `if` still attaches to its field
(`if p { x: v @kstatus() }` reports the attribute when `p` is false). Inside a `for` it
behaves, but relying on the difference would break on a CUE upgrade, and `k8s-objects` needs
the parameter.

**An annotation on each rendered object** (`app.oam.dev/health-check: kstatus`) as the
signal. Works per object and could serve the resource tree too, but stamps metadata onto
users' objects for an evaluation-time concern, and is per object where the ask is per
definition. Kept in reserve for the resource-tree follow-up.

**A field on the definition's `status` (beside `healthPolicy`).** A static boolean in the
CRD. Cannot follow a parameter, so `k8s-objects` could not use it, and it is an API change
for no gain over a field in the policy.

**A `kstatus: true` shorthand.** Two spellings to keep in step for a block of three short
fields.

**An `include` list.** `exclude` covers every known case; two lists need a precedence rule.

**Strict by default for unknown kinds.** Safer for workflows, but turns every resource that
never reports status into a permanently unhealthy component. Opt-in strict plus exclusions
gives the same safety where it is wanted.

## Rollout

| Step | Change | Behaviour change |
|---|---|---|
| 1 | The block in health evaluation, the `k8s-objects` parameter, the webhook check, `sigs.k8s.io/cli-utils` | None until a definition sets the block |
| 2 | The Application `Ready` condition follows health | `Ready` is `False` while an Application is unhealthy or its workflow runs |
| 3 | Crates: tier blocks, markers, on by default, strict on the inline wrapper | Crate auxiliary tiers wait on readiness; an addon with an inline crate waits for the crate's Application |

No feature gate: the block is the opt-in, and crates are new.

## Relationship to Other KEPs

| KEP | Relationship |
|---|---|
| [2.13 Addons](../2.13-addons/README.md) | Specifies kstatus-gated auxiliary readiness. Step 3 implements it for crate tiers. |
| [2.20 Crate versioning](../2.20-crate-versioning/README.md) | Owns the `_crate.cue` / `v<N>/_version.cue` layout this extends with a `kstatus` block and the auxiliary marker. Its tier model (auxiliary before definitions) is what the gate enforces. |
| [2.18 Config CRDs](../2.18-config-crds/README.md) | Source of the `// +sensitive` comment-marker convention the auxiliary marker follows. |
| [2.24 Component configuration](../2.24-component-config-policies/README.md) | Moves per-resource behaviour onto the component through an annotation contract. Health is evaluated by the definition, so this KEP keeps it in the definition; if 2.24's contract lands, a per-resource health annotation is the natural place for the rejected annotation alternative. |
| [2.2 Spoke controller](../2.2-spoke-controller/README.md) | Health evaluation moves to the spoke under vNext. The block travels with the definition, so it moves with it unchanged. |

## Relationship to the vNext Roadmap

vNext replaces `output:`/`outputs:` with an `outputs: []` list carrying `statusPaths` per
entry. A per-entry kstatus setting fits that list naturally, and could supersede `exclude`
by output name. Until then the block is per definition, which works on today's model and
lands in 1.x.

## Open Questions

- **Strict as a definition default later?** Once real definitions use the block, strict may
  prove the better default for kinds without built-in rules.
- **`Unknown` as unhealthy.** kstatus's `Unknown` is mapped to unhealthy because it gates
  workflows. A resource flapping to `Unknown` would stall a workflow; is that right?
- **Per-object strict.** Deferred until a crate needs it; if it arrives, the marker
  vocabulary and the block both grow.
- **The resource tree.** Should `vela status --tree` and VelaUX's resource graph read these
  results rather than their own checks?
- **Trait outputs.** Covered by the same code path; is there a case where a trait wants
  kstatus but its component does not?

## Verified Versus Asserted

**Verified by tests in 1.12.** The block's rules: opt-in, AND with `isHealth`, kstatus
alone without `isHealth`, strict, exclusions, the message, `context.status.kstatus`, strict
decoding and the webhook refusal, and composition down a definition chain
(`pkg/cue/definition/health`, the definition webhooks). `k8s-objects` with and without the
parameter against a rolling Deployment and a custom resource (`vela def test`). The
`Ready` condition's derivation and that every status write carries one (unit), and on a
running and an unhealthy Application (envtest). The crate tier block, the marker in YAML,
CUE and `hub/` files, and the rendered tier properties, flat and split by placement
(`pkg/crate`, `pkg/crate/service`), and the strict inline wrapper (`pkg/addon`).

**Verified by prototype.** That `@kstatus()` field attributes are readable with
`cue.Value.Attribute`, including arguments, and that an attribute inside a disabled `if`
still attaches to its field while one inside a `for` does not (cue v0.14.1). That adding
`sigs.k8s.io/cli-utils` v0.37.2 to kubevela adds one `go.mod` line and moves no Kubernetes
module.

**Verified by reading code.** kstatus's decision order and its step 6 default
(`pkg/kstatus/status/status.go`, `generic.go`). That a KubeVela Application's `Ready`
condition meant only that the last reconcile succeeded (`application_controller.go`). That
crate auxiliary tiers and the inline wrapper are emitted as `k8s-objects`
(`pkg/crate/service/render.go`, `pkg/addon/crate_inline.go`). That no existing definition
in kubevela, vela-go-definitions, velaux or workflow defines a `kstatus` field.

**Asserted, not verified.** That strict mode's evidence rule is right for the custom
resources crates actually ship (Crossplane XRDs, KRO graphs), and that a non-strict tier
reads them correctly against a real cluster: no e2e run covers a tier waiting on readiness.
That the comment marker survives the YAML tooling crate authors use. Behaviour of the
`Ready` condition under multi-cluster dispatch.
