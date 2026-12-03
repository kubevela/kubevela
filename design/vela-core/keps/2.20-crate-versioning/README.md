# KEP-2.20: Crate & API Line Versioning

**Status:** Ready for Review
**Parent:** [vNext Roadmap](../README.md)
**Depends on:** [KEP-2.13](../2.13-addons/README.md)

This KEP covers the crate identity model, API line naming convention, type reference resolution, and API line deprecation lifecycle. It is an **advanced feature** for platform teams managing versioned capability APIs across large numbers of consumers; teams that need to introduce breaking changes without immediately disrupting consumers, run `v1` and `v2` API lines simultaneously, and give consumers a migration window before old lines are removed.

The versioning model is implemented at the **X-Definition level** (`spec.crate` and `spec.apiVersion` are fields on the definitions themselves, not on the addon). Addons are the delivery mechanism; the `crates/` directory structure is opt-in. Addons using only `definitions/` continue to work and receive the full benefit of KEP-2.13 (continuous reconciliation, drift correction, stale cleanup) without adopting this model. The declarative addon lifecycle (Addon CR, reconciliation, drift correction) is covered in [KEP-2.13](../2.13-addons/README.md).

## What 1.12 Builds

KubeVela 1.12 ships the crate format, Form 3 references, crate registries, the crate's own Application and the deprecation marks. The rest of this KEP is the design those build towards; each section says where 1.12 stops.

| Area | 1.12 | Not in 1.12, planned |
| --- | --- | --- |
| Identity | `spec.crate`, `spec.apiVersion` on all five definition kinds; `{crate}-{apiVersion}-{name}` names; the identity checked on every write | Definition locks on the `ApplicationRevision`; `resolvedType`/`resolvedDefinition` in status |
| References | Form 1 (`bucket`, legacy only) and Form 3 (`aws-s3/v1/bucket`) | Form 2 (`v1/bucket`) is refused, not planned |
| Crate source | `_crate.cue`, `v<N>/_version.cue`, `v<N>/definitions/`, `auxiliary/` (with `hub/`), DefKit crates, line `source` modules | `_crate.cue` `context.required`, `metadata`, `labels`; auxiliary CUE with `parameter` and `context` |
| Delivery | Inline crates and `crates/_imports.cue` in addons; `type: crate` components behind the alpha `EnableCrateComponent` gate; `vela crate deploy` from a registry or a crate directory; OCI and git registries | `_imports.cue` per-line version ranges; a built-in `vela` crate |
| Context | A crate's own `parameter`, `context.crate`, `context.namespace`, `context.cluster`, `context.apiVersion`, and the read-only `vela/kube` package | Platform-supplied context from `Config` resources |
| Lifecycle | `definition.oam.dev/deprecated`, `permit-deprecated-usage` and `retired`; `app.oam.dev/allow-deprecated`; a deselected line kept while in use | `AddonCrateStatus`; detection conditions; the legacy to crate transition; the parameter schema check policy; recording which gate skipped a crate or line |
| Testing | `vela def test` with `#CrateRender`, and every line of a crate checked without a case | |

A `type: crate` component needs the alpha `EnableCrateComponent` feature gate, off by default; an addon that imports crates declares it in `metadata.yaml`'s `system.featureGates`. An addon's inline crates install without it: an administrator enables the addon.

## Mental Model

A component's `type` names a definition by the canonical triple **`(crate, apiVersion, definitionName)`**, written as `aws-s3/v1/bucket`. The installed name is derived from the triple, so admission and render resolve it with one direct read and no search, and every part of the definition's identity must agree with the triple or the reference is refused. **API version** (`v1`, `v1beta1`) is the stability contract the application author binds to; a given API line is a promise that the parameter schema remains fulfillable for its lifetime. **Crate** is the delivery and namespace boundary, not the contract; two crates can publish independent `v1` lines for the same definition name without collision. Breaking a parameter contract requires a new API line, not an in-place edit.

> **1.12 implementation note:** the triple is resolved again on every admission and render, not locked into the `ApplicationRevision`. Since Form 3 derives the name, the result only changes when the definition under that name does. Locking it is planned; see [Definition Lock Model](#definition-lock-model).

## Problem

KubeVela Applications act as a contract between Platform Engineering teams and platform users, abstracting away underlying platform complexity. The X-Definition suite (`ComponentDefinition`, `TraitDefinition`, `WorkflowStepDefinition`, `PolicyDefinition`, `SourceDefinition`) is that contract (the stable surface through which users declare what they need).

But today, definitions have no stable identity model. This creates several concrete problems for teams managing capability APIs at scale:

- **Addon updates are dangerous**: Upgrading an addon replaces its definitions in place. A breaking parameter change (a renamed field, a new required property, a changed output schema) lands on every consumer immediately. There is no migration window, no coexistence period, no warning. The practical consequence is that platform teams avoid upgrading addons, or resort to appending `-v2` to definition names and treating the new version as an entirely separate resource.
- **No stable type reference**: There is no stable `type` syntax that survives addon upgrades. Applications break silently when the definitions they depend on are replaced out from under them.
- **Semver is a release concept, not an API stability concept**: Addon semver tracks which *release* shipped a definition, not whether the parameter contract remains fulfillable across upgrades. Users pin to specific addon versions as a workaround, but this is operationally fragile: definitions may not be present on freshly built clusters, may be garbage-collected, and the pin provides no guarantee against breaking parameter changes.
- **No deprecation lifecycle**: There is no mechanism to defer definition removal until Applications have migrated to a new API line. Disable removes definitions immediately, with no transition window.

The new model inverts this: the **API version** (`v1`, `v1beta1`) is the stable contract that users bind to. Crate authors are expected to treat an API line as a commitment that the parameter contract remains fulfillable for its lifetime; if the contract must be broken (for example by adding a new mandatory field), that requires a new API line, not an in-place modification. Best-effort tooling to detect obvious parameter schema violations is planned (see API Line Parameter Schema Check), but behavioral compatibility (including template logic, output schema, and auxiliary resource changes) is the crate author's responsibility and is not mechanically enforced.

## Goals

- **Make addon updates safer**: breaking changes to a definition's parameter contract should introduce a new API line, not an in-place replacement. The old line stays live until all consumers have migrated. Surfacing obvious parameter schema breakage (the `warn` or `reject` policy) is planned, and full behavioral compatibility (template logic, outputs, auxiliary resources) is not mechanically enforced.
- **Standardise versioned API delivery**: platform teams can publish, version, and deprecate capability APIs using the same conventions engineers already know from Kubernetes API evolution (`v1alpha1` → `v1beta1` → `v1`), replacing ad-hoc `-vN` definition name suffixes with a first-class model.
- Introduce the `crate` + `apiVersion` identity model at the X-Definition level (fields on the definitions themselves, stamped when a crate installs them)
- Install definitions from crate-aware addons under a stable naming convention encoding crate, definition name, and API line
- Enable API line coexistence: `v1` and `v2` lines installed simultaneously, so consumers can migrate at their own pace without a flag day
- Implement context-aware line installation via a CUE `enabled` expression in `_crate.cue` and `_version.cue`
- Implement API line deprecation and removal driven by line presence/absence in new addon versions, with blocking-reference checks enforcing that no consumer is broken silently
- Maintain full backwards compatibility with existing addons and un-versioned definitions (the crate system is opt-in)

## Ecosystem Overview

The following diagram shows how the actors in the ecosystem relate; from crate authors publishing independent versioned artifacts, through platform teams bundling them into addons, to CD tooling and the addon controller delivering them to the cluster.

```mermaid
flowchart LR
    subgraph Authors["Crate Authors"]
        MA["Develop crate<br/>(aws-s3/, postgres/, …)"]
        MP["vela crate publish"]
        MA --> MP
    end

    subgraph PT["Platform Teams"]
        PA["Bundle crates into addon<br/>(_version.cue source references)"]
        PP["Publish addon to registry"]
        PA --> PP
    end

    subgraph Registries["Registries (OCI / Git)"]
        MR[("Crate artifacts<br/>ghcr.io/org/aws-s3-crate:v1.5.x")]
        AR[("Addon source<br/>OCI / Helm / Git registry")]
    end

    subgraph CD["CD Tooling (Flux / Argo CD)"]
        GIT["Addon CRs in Git"]
        APPLY["Apply Addon CR to cluster"]
        GIT --> APPLY
    end

    subgraph Cluster["Cluster"]
        AC["Addon Controller"]
        INST["Definitions installed<br/>API live"]
        AC --> INST
    end

    MP --> MR
    MR --> PA
    PP --> AR
    AR -->|fetch addon source| AC
    MR -->|fetch crate artifacts| AC
    APPLY -->|create/update Addon CR| AC
```

## Definition Identity: crate, apiVersion, name

Two new optional fields are added to all Definition CRD specs:

```go
// Added to ComponentDefinition, TraitDefinition,
// WorkflowStepDefinition, PolicyDefinition, and SourceDefinition.

// Crate is the globally unique crate identifier this definition belongs to.
// Set when a crate installs the definition, but may also be set by hand on a
// hand-authored definition to opt into the crate identity and API line model.
// Absent for legacy definitions outside the crate system.
// +optional
Crate string `json:"crate,omitempty"`

// APIVersion is the API line identifier for this definition (e.g. "v1", "v2", "v1beta1").
// Must follow the Kubernetes API stability level convention: v{N}, v{N}beta{M}, or v{N}alpha{M}.
// The CRD schema enforces the pattern ^v\d+(alpha\d+|beta\d+)?$
// Set when a crate installs the definition, or by hand with Crate.
// Absent for legacy definitions outside the crate system.
// +optional
APIVersion string `json:"apiVersion,omitempty"`
```

| Field | Example | Set by | Visible to |
|---|---|---|---|
| `spec.crate` | `aws-s3` | the crate install, or by hand | Operators, resolution logic |
| `spec.apiVersion` | `v1` | the crate install, or by hand | Application authors (for `type: aws-s3/v1/bucket`) |
| `spec.version` | `v1.2.3` | the definition author | Operators (internal, not for pinning) |

`spec.version` continues to work exactly as today. Application authors should never reference it directly. `spec.apiVersion` is the user-facing stable contract identifier.

`spec.apiVersion` is validated by the CRD schema against the pattern `^v\d+(alpha\d+|beta\d+)?$` (the Kubernetes API stability level convention). Values such as `1.0`, `v1.2`, `latest`, or arbitrary strings are rejected. Valid examples: `v1`, `v2`, `v1beta1`, `v1alpha2`. `spec.crate` must be a DNS-1123 label.

The canonical identity of a definition within the crate system is the triple
`{crate}/{apiVersion}/{name}`. All three must be present for a definition to
participate in versioned resolution; the definition webhook refuses one of `spec.crate` and `spec.apiVersion` without the other, and a definition with neither is a non-crate definition, resolved by exact name match only. The canonical
triple is the authoritative reference used by admission, render and the deprecation check.

**Two independent models.** A definition is either *legacy* (no `spec.crate`, no `spec.apiVersion`, resolved by exact name only) or *versioned* (both fields present, participates in the crate system and canonical triple resolution). There is no partial participation. The two models do not intersect at resolution time.

> **Lock and immutability:** see [Definition Lock Model](#definition-lock-model) below for how the canonical triple would be stored and how immutability would be enforced. Not in 1.12, planned.

## Definition Naming Convention

Definitions installed by the crate system are named using the pattern:

```
{crate}-{apiVersion}-{definition-name}
```

The API version sits before the definition name, reflecting the containment hierarchy: the definition belongs to an API line which belongs to a crate. This also means DefinitionRevision counters (appended as `-v{N}`) are unambiguously attached to the definition name rather than the API line:

| Crate | Definition | API Version | Installed Name | DefinitionRevision example |
|---|---|---|---|---|
| `aws-s3` | `bucket` | `v1` | `aws-s3-v1-bucket` | `aws-s3-v1-bucket-v3` |
| `aws-s3` | `bucket` | `v2` | `aws-s3-v2-bucket` | `aws-s3-v2-bucket-v1` |
| `aws-s3` | `encryption-policy` | `v1beta1` | `aws-s3-v1beta1-encryption-policy` | `aws-s3-v1beta1-encryption-policy-v2` |
| `postgres` | `database` | `v1` | `postgres-v1-database` | `postgres-v1-database-v1` |

If the derived name exceeds 253 characters, it is truncated and an 8-character hash suffix appended:

```
{truncated-prefix}-{8-char-hash}
```

The hash is computed over the full untruncated name (stable across reconcile cycles), and the untruncated name is kept in the `definition.oam.dev/crate-full-name` annotation. The `definition.oam.dev/name` label is truncated the same way at 63 characters.

**Why not use DefinitionRevisions for coexistence?** `DefinitionRevision` tracks history within a single definition; only one revision is "current". Applications pinning `type: bucket@v5` are frozen on a historical snapshot with no maintained evolution path. API lines are different: `aws-s3-bucket-v1` and `aws-s3-bucket-v2` are two *simultaneously active, independently maintained* definitions; both receive updates, both are "current", and teams migrate between them on their own schedule. The two mechanisms are complementary: DefinitionRevisions still track the update history *within* each API line.

**Breaking change note**: This naming convention is a breaking change for tooling that hardcodes definition names. Legacy definitions (installed from an addon's `definitions/`) keep their existing names. Migration guidance must address tools that reference definition names directly.

## Definition Labels and Annotations

All crate-managed definitions carry a standard label and annotation set:

**Labels** (used for fast selector-based lookups):

```yaml
labels:
  definition.oam.dev/crate: aws-s3
  definition.oam.dev/crate-api-version: v1
  definition.oam.dev/name: bucket
  addons.oam.dev/name: aws-s3        # the crate's name, whoever installed it
```

**Annotations** (internal metadata):

```yaml
annotations:
  definition.oam.dev/crate-full-name: aws-s3-v1-bucket
```

The full-name annotation, the name label and the object name must all agree with `spec.crate` and `spec.apiVersion`; the definition webhook refuses a write where they don't, naming the value it expected. The crate version, the lines installed and their sources are recorded once, on the crate's Application rather than on each definition (see [API Changes](#api-changes)).

**Lifecycle marks** (set as the line's state changes):

```yaml
labels:
  definition.oam.dev/deprecated: "true"                 # a new use is refused
  definition.oam.dev/permit-deprecated-usage: "true"    # optional: a new use is admitted with a warning
  definition.oam.dev/retired: "true"                    # no new use; an Application using it stops reconciling
annotations:
  definition.oam.dev/deprecated-by: addon:aws@1.3.0     # what first left it out: addon:<addon>@<version> or crate:<crate>@<version>
```

`custom.definition.oam.dev/deprecated`, the older spelling, is read as the same mark. There is no `deprecated-at` or `disabled` mark.

## Type Reference Syntax

> **Design exploration:** [Design 01](./design/01-crate-crd.md) proposed dropping Form 2 (`v1/bucket`, crate-discovered) and keeping only the legacy unqualified form (`bucket`) and the fully qualified form (`aws-s3/v1/bucket`). 1.12 adopts that part: a two-segment reference is refused. Design 01's namespace-per-crate resolution (a definition named `v1-bucket` in `vela-crate-aws-s3`) is not adopted; Form 3 resolves to `aws-s3-v1-bucket` by the naming convention above.

> **Design principle:** The API version is the stability contract. Any reference form that
> guesses or discovers the version undermines that contract; and anyone using the crate
> versioning system has already opted in to caring about it. The crate is written too, so
> a reference never depends on what else is installed.

Applications reference definitions using an extended type syntax. For a summary of which
form to use in each context, see [Recommended Usage](#recommended-usage) below. The same
syntax applies wherever an Application names a definition: components, traits, policies,
workflow steps and sources.

```yaml
components:
  # Form 3: Fully qualified. Crate and API version are both explicit; resolution is
  # fully deterministic. The only way to reference a crate-backed definition.
  - name: my-bucket
    type: aws-s3/v1/bucket

  # Form 1: Unqualified name only. Legacy path for definitions outside any crate:
  # exact-name match, no crate system involvement.
  # If the matched definition has spec.crate set, admission is rejected:
  # versioned definitions must use Form 3.
  - name: my-bucket
    type: bucket
```

The `type` field is parsed by segment count:

| Segments | Form | Pattern | Nickname |
|---|---|---|---|
| 1 | Form 1 | `{definition-name}` | Unqualified |
| 2 | (refused) | `v1/bucket` | Form 2 in earlier drafts; not supported |
| 3 | Form 3 | `{crate}/{apiVersion}/{definition-name}` | Fully qualified |

A two-segment reference is refused with a message naming the two forms that are supported. The numbering keeps "Form 3" for the fully qualified form, as every earlier draft and the error messages call it.

The order mirrors both the installed name convention (`{crate}-{apiVersion}-{definition-name}`)
and the Kubernetes API URL structure (`/apis/{group}/{version}/{resource}`). There is no
separate `crate` field on the component; crate scoping is expressed entirely within `type`.

**Form 3 is the canonical reference form**; it encodes the full triple directly without a search and is safe from the moment it is written.

**Choosing a form:**

| Scenario | Form |
|---|---|
| A crate-backed definition, anywhere | **Form 3** (`crate/apiVersion/name`) |
| Legacy un-versioned (hand-authored or `definitions/`) definition | Form 1 (`name`): exact-name match (non-crate path only) |

**Form 1 is for non-crate definitions only.** No version is involved; resolution is a
direct name lookup. If the matched definition has `spec.crate` set, admission is rejected.

### Resolution Rules

Resolution is normalisation: the type reference resolves to the canonical triple
`{crate}/{apiVersion}/{name}`, and from that to the installed name, before any downstream
operation. Admission resolves it to check the reference; render resolves it again to read
the definition. For non-crate definitions (no `spec.crate`), only exact-name matching applies
and no canonical triple is produced; those definitions are outside the crate versioning system entirely.

The three rules that govern all versioned resolution:

1. **Version is always explicit.** There is no version inference or fallback. A type string without an explicit `apiVersion` segment is not a versioned reference.
2. **Crate is always explicit.** There is no search across crates, so two crates shipping the same name at the same API line never make a reference ambiguous.
3. **Identity must agree.** The definition under the derived name must carry the same crate, API version and short name in `spec.crate`, `spec.apiVersion`, the full-name annotation and the identity labels. The object name alone can't tell `a/v1/b-v1-c` from `a-v1-b/v1/c`, so the whole identity is checked.

> **Planned:** a fourth rule, that `crate` and `name` are bound permanently once a component is admitted and only `apiVersion` may change, needs the [Definition Lock Model](#definition-lock-model). Not in 1.12.

Form selection is determined solely by parsing the `type` string (segment count, and an
API version that matches `^v\d+(alpha\d+|beta\d+)?$` in the middle segment). There is no fallback between forms.

**Form 3** (`{crate}/{apiVersion}/{definition-name}`):
1. Derive the CR name from the naming convention (`{crate}-{apiVersion}-{definition-name}`, with truncation and hash if needed) and read it directly. No selector query.
2. Found, and its identity agrees with the three segments: accept.
3. Found, with no `spec.crate` or an identity that disagrees: reject, naming what the definition actually is.
4. Not found: reject as the definition lookup does for any missing definition.

**Form 1** (`{definition-name}`):
0. Unless the type is pinned (`name@v1`), a definition of the same kind that declares it
   replaces `name` (see [Replacing an older name](#replacing-an-older-name)) is used, even
   while a definition named `name` is still installed.
1. Exact-name read (`metadata.name = name`):
   - Found, `spec.crate` absent → legacy path: accept.
   - Found, `spec.crate` present → **reject**: this is a versioned definition; use Form 3.
   - Not found → reject: definition not found. When crate-backed definitions with that short name exist, the message lists them as Form 3 references; it never resolves to them.

Form 1 is the unchanged pre-crate resolution path. It has no knowledge of crates or API lines.

> **Legacy priority yields only to a declared replacement.** Because legacy authors have no
> syntax available to disambiguate (`type: bucket` is already maximally specific for a
> non-crate definition), the exact-name read resolves before any crate lookup. Installing a
> crate definition with label `definition.oam.dev/name=bucket` does **not** shadow an
> existing non-crate definition named `bucket`. Only a definition whose `replaces` names
> `bucket` takes over its unpinned Form 1 references, with a warning and a `Redirected`
> condition; `bucket@v1` still renders the legacy definition.

**API version stability ordering:** Stability class takes absolute precedence over version
number. This ordering is relevant for the deprecation lifecycle; it is never used to
select among candidates, since a reference always names one. The ordering, highest first:

1. `vN` - stable, N descending (`v2` > `v1`)
2. `vNbetaM` - beta, N descending, M descending (`v2beta1` > `v1beta2` > `v1beta1`)
3. `vNalphaM` - alpha, N descending, M descending (`v2alpha1` > `v1alpha2`)

This means `v1` (stable) always ranks above `v2beta1` (beta), which always ranks above
`v3alpha1` (alpha), regardless of the version number. A `v2alpha1` line installed alongside
a `v1` stable line does **not** shadow the stable line; they are distinct API lines and
an author must explicitly choose which one to reference. This follows the
[Kubernetes API versioning convention](https://kubernetes.io/docs/reference/using-api/#api-versioning), not semver.

```mermaid
flowchart TD
    A([Application CREATE / UPDATE]) --> B["Parse type field"]

    B --> F3["Form 3: {crate}/{apiVersion}/{name}<br />Derived name - direct GET"]
    B --> F2(["2 segments: reject, use Form 3"])
    B --> F1["Form 1 (legacy): {name}<br />Exact GET only"]

    F3 --> DirectGet3["Direct GET using derived CR name"]
    DirectGet3 -->|Found, identity agrees| DepCheck
    DirectGet3 -->|Found, identity differs| E_Ident([Reject: names a different definition])
    DirectGet3 -->|Not found| E0([Reject: definition not found])

    F1 --> ExactGet1["Exact GET: metadata.name={name}"]
    ExactGet1 -->|Found, no spec.crate| DepCheck
    ExactGet1 -->|Found, has spec.crate| E_CrateBackedForm1([Reject: versioned definition - use Form 3])
    ExactGet1 -->|Not found| E0

    DepCheck{Deprecated or retired?}
    DepCheck -->|No| Allow([Allow])
    DepCheck -->|Deprecated, already used by the stored Application| Warn([Allow with a warning])
    DepCheck -->|Deprecated, listed in app.oam.dev/allow-deprecated<br/>or permit-deprecated-usage set| Warn
    DepCheck -->|Deprecated, new use| E3([Reject: definition deprecated<br />Migrate or list it in app.oam.dev/allow-deprecated])
    DepCheck -->|Retired, new use| E4([Reject: definition retired])
```

### Resolution Stability Summary

| Form | Crate | API version | Production use |
|------|---|---|---|
| **3** `aws-s3/v1/bucket` | Explicit | Explicit | ✅ Fully deterministic from first admission |
| **1** `bucket` | None | None (outside crate system) | ✅ Legacy path; exact-name match for non-crate definitions only |

> **Note:** If the matched definition has `spec.crate` set, admission is rejected (Form 1 cannot address versioned definitions). This is not a Form 1 failure mode; it is a model mismatch.

**To upgrade to a new API line**, the Application author updates `type` to the new
version (e.g. `type: aws-s3/v2/bucket`). There is no implicit upgrade path; a spec change
that does not change the `type` string keeps resolving to the same definition. The one
exception is opt-in and declared by the new definition: see
[Replacing an older name](#replacing-an-older-name).

**Adding a new API line (v1 → v2 coexistence):** When a `v2` API line is added to an
existing crate, both `aws-s3-v1-bucket` and `aws-s3-v2-bucket` are installed
simultaneously. Applications referencing `aws-s3/v1/bucket` keep resolving to `v1`;
neither the addon upgrade nor any unrelated spec change alters that. To migrate
to `v2`, the author changes `type` to `aws-s3/v2/bucket`. The `v1` line
remains active until deprecated and removed.

### Definition Lock Model

> **Not in 1.12, planned.** Nothing below is built: 1.12 resolves Form 3 again on every admission and render, which is deterministic because the name is derived. The lock adds immutability on top (a component can't change its crate or name in place) and an audit record of what each revision resolved to.

The **definition lock** is the per-component binding record stored in
`ApplicationRevision.spec.definitionLocks`. The lifecycle is: **input → resolve once → store canonical triple →
reuse directly**. Form 3 writes a `ComponentDefinitionLock` entry at first
admission as an immutability baseline. On every subsequent admission the webhook reads the stored triple from
`ApplicationRevision`. `.status.services[i].resolvedDefinition` is a read-only projection of the lock for human
readability; it carries no binding authority.

**With a lock**, migrating to a new API line still means updating `type`: the webhook derives the new
canonical triple from the Form 3 name, checks that `crate` and
`name` are unchanged from the stored lock, and updates the lock's `apiVersion`. A `type` change
that would alter `crate` or `name` is rejected; that is a contract replacement, not a migration.

**To reset the definition binding**, a platform operator removes the relevant
`ComponentDefinitionLock` entry from the `ApplicationRevision`. This returns the component
to its initial unbound state. The `.status.services[i].resolvedDefinition` projection reflects
the cleared state on the next status sync. Use it only when deliberately re-targeting a
component (to a different crate, say), not as routine maintenance.

**Lock staleness:** If the crate that owns a stored lock is
uninstalled, re-applying the Application fails ("stored definition not found") even if a
definition with the same name exists under a different crate or as a legacy definition.
Silently binding to a different definition after a crate uninstall would be a silent
contract change, which the crate system is designed to prevent.

```
Error: component "my-bucket" has a stored definition lock for "aws-s3-v1-bucket"
but that definition no longer exists. Remove the ComponentDefinitionLock entry from
the ApplicationRevision, then reapply with the replacement type.
```

```bash
# Find the current ApplicationRevision name
kubectl get application <app-name> -o jsonpath='{.status.latestRevision.name}'

# Remove the lock entry for the affected component
kubectl patch applicationrevision <revision-name> --type=json \
  -p='[{"op":"remove","path":"/spec/definitionLocks/<i>"}]'
```

Then update `type` to the replacement definition's Form 3 name and reapply; the webhook
writes a fresh lock.

## Recommended Usage

The guidance below summarises the most important usage rules for consumers and crate
authors. The single most impactful rule: **a crate-backed definition is always referenced
with Form 3 (`crate/apiVersion/name`)**; there is no shorter form for one. Within a given API line,
treat the parameter contract as stable: do not make breaking changes in place; introduce a
new API line instead. The subsections below expand on each rule.

### Use Form 3 for crate-backed definitions

`type: aws-s3/v1/bucket` is fully deterministic from the moment the
manifest is written. The CR name is derived without any search; the same
manifest resolves identically on any cluster where the definition is installed, which is
what Flux, Argo CD, version-controlled manifests and generated Applications need.

### Use Form 1 for legacy definitions only

Form 1 (`type: bucket`) is the legacy resolution path. It is the correct form for
hand-authored definitions that do not participate in the crate system (those with no
`spec.crate` field).

The choice between Form 1 and Form 3 is not a syntax preference; it is determined by
the definition itself. If a definition has `spec.crate` set, it is a versioned definition
and Form 1 cannot address it; the webhook rejects the reference and the author must use
Form 3. If a definition has no `spec.crate`, it is a legacy definition and
Form 1 is the only applicable path.

These two models do not overlap. Migrating a hand-authored definition into the crate
system requires setting `spec.crate` and `spec.apiVersion` on the definition (with the name,
labels and full-name annotation that go with them) and updating
all Application references to Form 3. That is a deliberate migration, not a
transparent upgrade.

### Treat API lines as stable contracts

An API line (`v1`, `v2`) is a convention that the parameter contract remains fulfillable for the lifetime
of that line. Do not make breaking changes within a line; introduce a new line instead.
A best-effort check for obvious parameter schema violations is planned (see
[API Line Parameter Schema Check](#api-line-parameter-schema-check)), but template body changes, output
schema changes, and auxiliary resource changes are outside the scope of static schema
comparison and are the crate author's responsibility to manage safely. Consumers who
reference `v1` are isolated from `v2` until they explicitly migrate.

### Migrating between API lines

Change the API version in `type`, in its own reviewable change:

```yaml
# Before
type: aws-s3/v1/bucket

# After: the new API line, explicit and reviewable in a pull request
type: aws-s3/v2/bucket
```

The old `v1` line remains available for any consumers that have not yet migrated.

## Crate Structure in Addon Source Tree

> **Design exploration:** the design notes reconsider the Crate as a first-class, independently installable, publishable capability rather than only a subtree of an addon source. See [Design 01](./design/01-crate-crd.md) (Crate identity, namespace-per-crate, crate-owned Application) and [Design 02](./design/02-namespace-and-tenancy.md). 1.12 takes the crate-owned Application from it (one `crate-<name>` Application per crate, below) and installs a crate on its own through a `type: crate` component or `vela crate deploy`; namespace-per-crate is not adopted. A Crate is scoped to just definitions + the auxiliary resources that back them (no Schemas/ConfigTemplates/Views).

An addon's crates sit under `crates/`: each directory directly under it is an inline crate, found by its `_crate.cue`, and its lines are the directories whose names start with `v`, each holding a `_version.cue`. The full addon lifecycle (source resolution, drift correction, owned Application management) is covered in [KEP-2.13](../2.13-addons/README.md). This section describes only the crate source tree layout and how 1.12 installs it.

There are two ways to include crates in an addon source tree: **inline** (definitions authored directly in the addon) and **imported** (a crate, or definition modules, fetched from a configured crate registry when the addon renders). Both can coexist in the same addon.

**One Application per crate.** However it is installed, a crate renders one Application, `crate-<name>` in `vela-system`, holding its auxiliary resources and definitions as components. An addon wraps each inline crate's Application in a component of its own Application, and renders each imported crate as a `type: crate` component; a standalone install is a `type: crate` component in any Application, which is what `vela crate deploy` writes. `vela crate deploy ./dir` renders the crate on the CLI's machine instead and wraps its Application in a `k8s-objects` component, as an addon does an inline crate. A crate installs once per cluster: a second install of the same crate from a different Application is refused. Its definitions install into the namespace of the Application that installs it (`vela-system` for an addon enabled from the CLI).

### Inline Crates

Crates authored directly inside the addon source tree:

```
my-addon/
  metadata.yaml
  template.cue
  resources/                # Tier 1: addon infrastructure; compiled into owned Application
  definitions/              # legacy path; still supported
  crates/
    aws-s3/
      _crate.cue            # crate identity
      auxiliary/            # Tier 2: crate-wide auxiliary (XRDs - singleton, shared across API lines)
        hub/                #   objects that stay on the hub whatever the installer's placement
      v1/
        _version.cue        # API line v1 metadata
        definitions/
          bucket.cue
          encryption-policy.cue
        auxiliary/          # Tier 3: API-line auxiliary (Compositions, KRO ResourceGraphDefinitions)
      v2/
        _version.cue        # API line v2 metadata
        definitions/
          bucket.cue
        auxiliary/
    postgres/
      _crate.cue
      auxiliary/            # Tier 2: crate-wide auxiliary (XRD)
      v1/
        _version.cue
        definitions/
          database.cue
        auxiliary/          # Tier 3: API-line auxiliary (Composition for v1)
```

A line's `definitions/` holds ordinary definition files (`.cue` in the `vela def` format, or `.yaml`), each named by its short name (`bucket`). They must not set `spec.crate` or `spec.apiVersion`: the install stamps the identity, and a file that sets it is refused. A line with no definitions is refused unless its `_version.cue` names a `source` module or the crate is a DefKit crate. Test files (`*_test.cue`, and the crate's top-level `tests/`) stay with the source and are never installed.

### Imported Crates - `_imports.cue`

For addons that bundle independently published crates rather than authoring definitions inline, `crates/_imports.cue` names each one. Each crate entry becomes a `type: crate` component of the addon's Application, named `crate-<crate>` on a first install (an upgrade keeps the name the installed addon gave it), so an addon with crate imports needs the `EnableCrateComponent` gate and declares it in `metadata.yaml`'s `system.featureGates`. A `modules` entry renders as an inline crate does.

```
my-addon/
  metadata.yaml
  template.cue
  crates/
    _imports.cue            # all external crate references declared here
```

```cue
// crates/_imports.cue
imports: [
	{
		crate:    "aws-s3"
		registry: "org-crates"
		version:  "~1.0.0"
		// runtime objects go where the addon's own topology policy puts them
		runtimeClusters: fromPolicy: "spokes"
	},
	{
		crate:    "postgres"
		enabled:  false           // a literal: kept in the file, not installed
		registry: "org-crates"
		version:  "1.4.2"
	},
	{
		crate: "microservice"     // definition modules, each installed as one line of a crate named microservice
		modules: {
			v1: {name: "microservice-defs", registry: "org-crates", version: "~1.0.0"}
			v2: {name: "microservice-defs", registry: "org-crates", version: "~2.0.0"}
		}
	},
]
```

`_imports.cue` is literal data: no `parameter`, no `context`, no expressions. Which lines of an imported crate install for the parameters chosen, and the values the addon passes its parameters, are in the addon's `metadata.cue` ([KEP-2.33](../2.33-conditional-addons/README.md)), and the crate's own `enabled` still applies.

**`imports` fields:**

| Field | Type | Description |
|-------|------|-------------|
| `crate` | string | The crate name. For a crate source it must match the fetched crate's `_crate.cue`. |
| `enabled` | bool | A literal; `false` leaves the entry out. Absent is `true`. |
| `registry` | string | Name of a crate registry configured in vela-system (`vela crate registry add`). The crate name is resolved within this registry. Empty selects the only configured registry, or the one named `catalog` when there are several. An `oci` or `git` address is refused. |
| `version` | string | An exact version or a semver range (`~1.2.0`, `">=1.2.0 <2.0.0"`). A range resolves to the highest matching version the registry lists. Empty is the highest published. |
| `modules` | map | In place of `registry` and `version`: a definition module per line, `<line>: {name, version, registry?}`, each installed as that line of a crate named `crate`, stamping `spec.apiVersion` on its definitions. |
| `runtimeClusters` | object | Where the crate's runtime objects go: `{clusters?, clusterLabelSelector?, allowEmpty?}`, or `{fromPolicy: <name>}` naming one of the addon Application's topology policies. Absent, they go where the addon goes; an addon with several topology policies needs one named. Refused on a module import, whose definitions stay on the hub. |

Which lines of an imported crate install is narrowed only in `metadata.cue`, under `crates.<name>.lines`.

> **Read until v1.13:** the 1.12.0-alpha.3 shape, `sources: [{registry, version, versions?}]` (one entry) and `placement` for `runtimeClusters`. `versions` was never enforced and is ignored with a warning that points at `metadata.cue`.

An inline crate (`crates/<name>/`) goes where the addon goes too. To pick one of several topology policies, it names one in its own `_crate.cue`, beside its class default (see [_crate.cue Fields](#_cratecue-fields)):

```cue
// crates/edge-kit/_crate.cue
placement: "hub"
runtimeClusters: fromPolicy: "spokes"
```

> **Not in 1.12, planned:** several version ranges for one crate, each for some of its lines (`~1.0.0` for `v1`, `~2.0.0` for `v2`). In 1.12 a crate import installs the lines one version enables; a definition module per line, through `modules`, is how lines from different releases sit side by side.

**Approved registries only:** vela-core fetches crates and definition modules only from registries configured in vela-system: the `vela-crate-registry` ConfigMap and its token Secrets, which only an administrator can write. Every source, in `_imports.cue`, in a line's `source`, and on a `type: crate` component, names a package as `{registry?, name, version}`, never by address. A raw `oci: {ref}` or `git: {url}`, or a `registry` value that is an address rather than a name, is refused when the source is parsed, with a message pointing at `vela crate registry add`. The artifact location is an infrastructure detail that belongs in registry configuration, not repeated across every `_imports.cue`; migrating to a different registry (from Artifactory to GHCR, say) changes no addon source file.

**Registry kinds:** a crate registry is an OCI registry, a Helm chart repository, or a git repository:

```bash
vela crate registry add oam-crates oci://ghcr.io/myorg/crates
vela crate registry add team --git https://github.com/myorg/platform.git --path crates [--token-stdin] [--tag-format 'v{version}']
```

A crate or a module may also name any addon registry: crate and addon registries are one list of names, and a name is refused in one if the other holds it. In a Helm chart repository a package is a chart in the index at its version, and the index digest is its revision. A GitHub, Gitee or GitLab addon registry is read through its API like a git registry: `<path>/<name>` at the tag of the version. An OSS addon registry holds one copy of a crate, at the version its `_crate.cue` declares, and no modules. `vela crate registry list` and `vela addon registry list` show both lists, with what each registry was added as; addons read the crate registries of the kinds they understand.

In a git registry, a crate or a definition module is the directory `<path>/<name>` at a tag. With the default tag format, `{name}-{version}` (`aws-s3-1.2.0`), one repository holds many packages released on their own; with `v{version}`, every package in the repository is released together, and a one-crate repository may keep its crate at `<path>` itself (the root when no path is set): `<path>/<name>` is read when it exists, `<path>` only when it does not. The fetch is shallow at the tag, refused above 50 MiB, over https (a token from the registry's own Secret), and reads no submodules or Git LFS content. What is read is cached by the commit the tag names, so an unchanged tag costs one reference listing. Publishing to a git registry is tagging the repository; `vela crate publish` and `vela def publish-module` push to OCI registries and ChartMuseum chart repositories.

**Version ranges:** `version` may be a semver range. It resolves at render time to the highest matching version the registry lists (OCI tags, a chart repository's index, or a git registry's tags), and is listed again at most once every 10 minutes per registry, name and range, so a newly published matching version installs on the first render after that. An exact version is never listed and never moves. A range that matches nothing fails the render, naming the range and the versions seen; what is installed stays. The resolved version, the range and the revision read (an OCI digest, an index digest or a git commit) are recorded on the crate's Application (see [`_version.cue` Fields](#_versioncue-fields)).

**Inline and imported crates may coexist** in the same addon; `_imports.cue` is processed alongside any inline `_crate.cue` directories present under `crates/`. A crate name declared twice (inline and imported, or by a hand-written `type: crate` component in the template too) is refused.

### Three-Tier Resource Model

The addon source tree supports three categories of deployable resources with distinct semantics and installation ordering. Together with the definitions they back, they form four conceptual layers:

```mermaid
graph TD
    subgraph Addon["Addon"]
        subgraph v1["API Line v1"]
            Defs1["<b>API Layer</b><br/>X-Definitions<br /><br/><i>ComponentDefinition, TraitDefinition,<br/>WorkflowStepDefinition, PolicyDefinition,<br/>SourceDefinition</i>"]
            Aux1["<b>Logic Layer</b><br/>v1/auxiliary/<br /><br/><i>Compositions,<br/>KRO ResourceGraphDefinitions</i>"]
        end
        subgraph vN["API Line vN"]
            DefsN["<b>API Layer</b><br/>X-Definitions<br/><br /><i>ComponentDefinition, TraitDefinition,<br/>WorkflowStepDefinition, PolicyDefinition,<br/>SourceDefinition</i>"]
            AuxN["<b>Logic Layer</b><br/>vN/auxiliary/<br /><br/><i>Compositions,<br/>KRO ResourceGraphDefinitions</i>"]
        end
        ModAux["<b>Crate Layer</b>  (crate-wide)<br/>crate/auxiliary/<br/><i>XRDs - singleton, shared across all API lines</i>"]
        Infra["<b>Infrastructure Layer</b>  (addon-wide)<br/>resources/  →  Owned Application<br/><i>Operators, CRDs, RBAC</i>"]
    end

    Defs1 -->|provisions via| Aux1
    DefsN -->|provisions via| AuxN
    Aux1 -->|references| ModAux
    AuxN -->|references| ModAux
    ModAux -->|runs on| Infra
```

The scoping hierarchy: Infrastructure (`resources/`) is **addon-wide**. Crate auxiliary (`crate/auxiliary/`) is **crate-wide** (shared across all API lines within a crate). Logic (`v{N}/auxiliary/`) and API (Definitions) are **per API line** (each line carries its own compositions and definitions, allowing v1 and v2 to have independent contracts and backing logic).

**Tier 1: Addon Application resources (`resources/`)**

The top-level `resources/` directory contains version-agnostic infrastructure the addon as a whole requires. These files are compiled into the addon's owned Application CR and support the full OAM workflow model (ordered component deployment, health gates, workflow steps, and conditions). Typical contents: operator deployments (Crossplane, KRO, cert-manager), CRDs, RBAC.

> **Note:** `resources/` components use built-in KubeVela types to install infrastructure; they do not reference crate definitions from the same addon, since definitions are the API *to* those resources, not the mechanism that installs them. If an addon needs to consume another addon's definitions, that is expressed through addon-of-addons composition (see KEP-2.13) rather than within a single addon's `resources/`.

**Tier 2: Crate-wide auxiliary resources (`crate/auxiliary/`)**

Each crate may contain a top-level `auxiliary/` directory for resources that are shared across all API lines within that crate. The primary use case is the Crossplane `CompositeResourceDefinition` (XRD) (a singleton resource that spans all versions and must exist before any API-line Composition referencing it is applied).

> **Crossplane note:** A single XRD serves multiple Composition versions (v1alpha1, v1beta1, etc.) by listing all served versions internally. The XRD cannot be split per API line; Crossplane does not support multiple XRDs for the same resource type. The crate-level `auxiliary/` directory is the correct home for this singleton. When transitioning to KRO, the XRD in `crate/auxiliary/` disappears entirely; each API line's `ResourceGraphDefinition` is self-contained and owns its own schema and version, making crate-level auxiliary unnecessary for KRO-based crates.

**Tier 3: API-line auxiliary resources (`v{N}/auxiliary/`)**

Each API line may contain an `auxiliary/` directory with resources specific to that line's contract (the logic layer that definitions in the line depend on at runtime). Typical contents: versioned Crossplane `Composition` objects (referencing the crate-level XRD at their specific version), or KRO `ResourceGraphDefinition` resources (self-contained, no crate-level XRD needed).

Auxiliary resources at both Tier 2 and Tier 3 are intentionally simpler than Tier 1: they are YAML manifests (one or more documents per file) or CUE files, each a plain Kubernetes object at the top level, and do not support OAM workflow steps. They are components of the crate's Application, wrapped in `k8s-objects` components, one per tier. An object with no namespace of its own installs into the namespace the crate's definitions install into.

**Multi-cluster placement of auxiliary resources**

Auxiliary resources must be deployable to spoke clusters, not only the hub. A Crossplane `Composition` or KRO `ResourceGraphDefinition` must exist on the same spoke where component Claims are submitted; applying it only to the hub is insufficient in any multi-cluster deployment.

Every auxiliary object is either **hub** (stays on the control plane) or **runtime** (follows the installer's placement). What decides it, strongest first:

| Source | Example | Applies to |
| --- | --- | --- |
| The object's own annotation | `resource.oam.dev/placement: runtime` | That object |
| The `hub/` folder | `auxiliary/hub/xrd.yaml`, `v1/auxiliary/hub/` | Objects in it with no annotation of their own |
| The line's default | `placement: "hub"` in `v1/_version.cue` | The line's auxiliary objects |
| The crate's default | `placement: "hub"` in `_crate.cue` | All auxiliary objects |
| Nothing set | | Runtime |

The installer asks for clusters: the `type: crate` component's `runtimeClusters` (`{clusters}` or `{clusterLabelSelector}`, with `allowEmpty`), an `_imports.cue` entry's `runtimeClusters` (the same fields, or `fromPolicy` naming one of the addon Application's topology policies), or `vela crate deploy --clusters` / `--cluster-selector`. `placement` stays the class (`hub` or `runtime`) an author writes; `runtimeClusters` is the target an installer picks. A component stored by 1.12.0-alpha.3 names its clusters `placement`, which is still read until v1.13. With no clusters asked for, runtime objects go to every cluster, the hub included, as an addon with `deployTo.runtimeCluster` and no `clusters` argument does: the runtime topology policy has an empty `clusterLabelSelector`, so a cluster that joins later gets them too, and on a single cluster they install on the hub. An addon's crates go where the addon goes. An imported or inline crate that sets no placement of its own reads it from the addon Application's topology policies: with none, the addon installs on the hub and so do its crates; with one (the addon's own, the one a `type: addon` component's `placement` adds, or the one `deployTo.runtimeCluster` adds for `vela addon enable --clusters`), the crates go where it selects; with several, each crate names one, an import with `placement.fromPolicy` in `_imports.cue` and an inline crate with `placement: fromPolicy` in its own `_crate.cue`, and enable refuses a crate that names none, listing the policies. **Definitions always stay on the hub**, whatever the placement.

When anything is runtime, each tier is split into a hub component and a runtime component, and the crate's Application gains two topology policies, `crate-hub` (the local cluster) and `crate-runtime` (the runtime clusters), and one deploy step per tier, run as a DAG:

| Step | Installs | Waits for |
| --- | --- | --- |
| `deploy-crate-hub` | The crate's hub auxiliary objects | Nothing |
| `deploy-crate-runtime` | The crate's runtime auxiliary objects | `deploy-crate-hub` |
| `deploy-crate-<line>-hub` | The line's hub auxiliary objects | `deploy-crate-hub` |
| `deploy-crate-<line>-runtime` | The line's runtime auxiliary objects | The crate's steps and `deploy-crate-<line>-hub` |
| `deploy-crate-<line>-definitions` | The line's definitions, on the hub | All of the above for that line |

A step with nothing to install is left out, along with any mention of it. Each step has its own override policy, `crate-<step>-override`, selecting its one tier. A deploy step finishes only when its tier is healthy on every cluster it targets, so a line's definitions wait until every placement cluster has that line's runtime objects, and the crate's. One line never waits for another. A crate whose auxiliary objects are all hub, or that has none, installs flat, with no deploy steps.

**Installation ordering**

Definitions are applied last; they are the go-live gate that signals the API is open for business:

```mermaid
flowchart LR
    A["Apply addon resources/"] --> B{Healthy?}
    B -- No --> B
    B -- Yes --> MA

    subgraph crates["Crate Application, for each crate"]
        MA["Apply crate/auxiliary/"] --> C1 & CN
    end

    subgraph v1["API Line v1"]
        C1["Apply v1/auxiliary/"] --> E1["Apply Definitions<br/>✓ v1 API live"]
    end

    subgraph vN["API Line vN  …"]
        CN["Apply vN/auxiliary/"] --> EN["Apply Definitions<br/>✓ vN API live"]
    end
```

1. The addon's own Application applies `resources/` (and, as today, its config templates, views and UI schemas).
2. Each crate's component depends on the addon's `resources/` components, so a crate installs only once they are healthy.
3. In the crate's Application, the crate-wide auxiliary tier (`crate/auxiliary/`, e.g. the Crossplane XRD) applies first.
4. For each enabled API line, in parallel:
   - `v{N}/auxiliary/` applies once the crate tier has (e.g. Crossplane Composition)
   - the line's definitions apply once its auxiliary tier has (go-live gate)

Each auxiliary tier counts as done once kstatus reads its objects ready ([KEP-2.30](../2.30-kstatus-health/README.md)), not merely once the API server has accepted them. A `kstatus` block in `_crate.cue` or `v{N}/_version.cue` (`enabled`, `strict`) tunes its scope's tier, and a `+kstatus=exclude` comment leaves one object out. The definitions tier is healthy once applied. The ordering guarantees below hold either way, since they are about one object existing before another is applied; readiness adds that a line's definitions wait for what backs them to work.

- **Infrastructure-before-logic**: Crossplane Compositions and XRDs are never applied before the Crossplane CRDs exist. Applying them before the operator is running fails immediately; the addon Application's health gate prevents that.
- **Schema-before-implementation**: Crossplane XRDs (crate-level) are always applied before any Composition (API-line-level) referencing them.
- **Logic-before-API**: Definitions are never visible to Application authors before the compositions backing them exist. Definitions land only once the full stack beneath them is applied.

These hold across placement classes: a line's definitions install only once its auxiliary objects, and the crate's, are healthy on every cluster they go to (see Multi-cluster placement of auxiliary resources, above).

On upgrade the same ordering applies; updated definitions land only after updated auxiliary resources are healthy.

Healthy means ready, not only applied: each auxiliary tier is judged with kstatus, on by default, so an XRD holds the next tier back until its `Established` condition is `True` (see [KEP-2.30](../2.30-kstatus-health/README.md#crates)).

If the addon's `resources/` do not reach Healthy, no crate installs. If an auxiliary tier fails to apply, the tiers after it and the line's definitions are withheld, and the crate's Application reports the failing component.

**Auxiliary resource content**

Auxiliary files are plain YAML (`.yaml`) or CUE (`.cue`). A CUE auxiliary file is compiled on its own, as a plain object: it may compute values within itself, but it reads no `parameter` and no `context`.

> **Not in 1.12, planned:** auxiliary CUE evaluated with the crate's parameters and context (`parameter.*`, `context.apiVersion` for line auxiliary, `context.cluster`), with the same expressive power as `enabled`: which XRD versions are served from a parameter, say, or a Composition's region from `parameter.region`.

```yaml
# crates/aws-s3/auxiliary/hub/xrd.yaml  ← crate-wide singleton, stays on the hub
apiVersion: apiextensions.crossplane.io/v1
kind: CompositeResourceDefinition
metadata:
  name: xbuckets.s3.aws.example.com
spec:
  versions:
    - name: v1alpha1
      served: true
      referenceable: true
  # ...

# crates/aws-s3/v1alpha1/auxiliary/composition.yaml  ← API-line specific
apiVersion: apiextensions.crossplane.io/v1
kind: Composition
metadata:
  name: aws-s3-v1alpha1-bucket
spec:
  # ...
```

The `AddonInclude` type in KEP-2.13 includes separate `auxiliary` categories for both crate-wide and API-line auxiliary resources alongside `resources`, `definitions`, `configTemplates`, and `views`; this allows addon composition scenarios to install auxiliary resources independently of top-level Application resources.

## _crate.cue Fields

```cue
// crates/aws-s3/_crate.cue
crate:   "aws-s3"
version: "1.0.0" // required, strict semver: the tag vela crate publish writes
type:    "cue"   // "cue" (default) | "defkit"

// parameter declares what an installer may set. enabled reads only these
// paths; reading one that isn't declared is refused when the crate is parsed.
parameter: {
	platformVersion: *"v1" | "v2"
}

// enabled is evaluated when the crate renders. Absent means true. If false, the
// entire crate is skipped: no auxiliary resources, no API lines, no definitions.
enabled: context.cluster.kubernetesVersion.minor >= 29

// placement is where auxiliary objects with no mark of their own go:
// "runtime" (the default) or "hub".
placement: "hub"

// runtimeClusters names, for an addon's inline crate, the addon topology
// policy its runtime objects follow. The installer picks clusters otherwise.
// runtimeClusters: fromPolicy: "spokes"

// system refuses the install, naming what is missing, when the hub doesn't meet it:
// vela, kubernetes and featureGates. Whether the cluster serves an API is not
// a requirement; a crate that depends on one takes it as a parameter.
system: {
	vela:       ">=1.12.0"
	kubernetes: ">=1.29.0"
}
```

`type: "defkit"` makes the crate's root a Go module and each `v<N>/` a defkit Go package. The vela CLI compiles each line to CUE when it runs `vela crate publish`, `vela addon package` (or push) and `vela def test`, and publishes the result as an ordinary CUE crate; vela-core never builds Go. A line's own `definitions/` files, if any, install alongside the compiled ones. `vela crate init <name> --type defkit` lays one out.

A definition module installed as a line, through a line's `source` or a line under an `_imports.cue` entry's `modules`, is the other way to ship definitions built elsewhere (DefKit among them) as an API line: the line is assigned where the module is installed, so two module versions can install as `v1` and `v2` side by side.

`version` is the crate's own semver tag, independent of the addon version, and every crate has one, an addon's inline crates included. It is read by `vela crate publish` to determine the registry tag (no `--version` flag needed in the common case). It will also be used by `vela crate validate --check-breaking` (planned for 1.13) to identify which previously-published artifact to compare against.

`enabled` is the crate-level equivalent of `_version.cue`'s `enabled`; disabling a crate is cleaner than disabling every API line individually. A literal `true` or `false` is the common case. An expression may read the crate's own `parameter`, its context (see [Cluster Context](#cluster-context)) and import `vela/kube`, the read-only package; it never reads the parameters of an addon installing it. A term that reads a parameter left unset (with no default) is false.

`parameter` is the crate's install schema. A `type: crate` component passes values in its `parameters` property; an addon's inline crate decides with the defaults.

`placement` is a class string, `"runtime"` or `"hub"`, in `_crate.cue` and in a line's `_version.cue`. `runtimeClusters: fromPolicy` is for an addon's inline crate, in `_crate.cue` only: it names one of the addon Application's topology policies, and the crate's runtime objects go where that policy selects. It is what an addon placed with several topology policies needs from each of its inline crates. `runtimeClusters` takes no other key there, and `vela crate publish` refuses a crate that sets it, since a published crate is not bundled with an addon and its installer places it.

`system` takes `vela` and `kubernetes` (semver constraints) and `featureGates` (vela-core gates that must be on). It refuses the install rather than leaving the crate out quietly; that is what `enabled` is for.

> **Not in 1.12, planned:** `metadata` (structured organisational fields such as `maintainedBy`, `stage`), `labels` (pass-through labels stamped on installed resources) and `context.required`. 1.12 doesn't read them.

### `instance` - Multi-Instance Addons

> **Deferred.** Multi-instance addon support (the `instance` field and its implications for definition scoping, namespace isolation, and deduplication) is out of scope for this KEP and will be addressed in a dedicated follow-on KEP. The `instance` field is reserved in `_crate.cue` but not implemented in the initial delivery.

## _version.cue Fields

```cue
// crates/aws-s3/v2/_version.cue

// apiVersion is the user-facing API line identifier.
apiVersion: "v2"

// enabled is evaluated when the crate renders, after the crate's own. Absent means true.
// context.apiVersion is "v2" here.
enabled: parameter.platformVersion == "v2"

// placement is the line's default for its auxiliary objects; it beats the crate's.
placement: "runtime"

// system adds to the crate's requirements for this line only.
system: kubernetes: ">=1.31.0"

// source names a published definition module this API line installs, in a
// configured crate registry (OCI or git); never an address. Optional: a line
// may ship its definitions as files in v2/definitions/ instead, or both.
// version is an exact version or a semver range.
source: {
	name:     "aws-s3-defs"
	registry: "myorg-crates" // default: the registry the crate came from
	version:  "~1.5.0"       // patch-compatible range: >=1.5.0 <1.6.0 - the highest matching version, listed at most every 10 minutes
}
// Wider minor range (allows all 1.x updates up to 2.0 - use with care):
// source: { name: "aws-s3-defs", version: ">=1.5.0 <2.0.0" }
//
// Exact pin (fully deterministic - no implicit updates):
// source: { name: "aws-s3-defs", version: "1.5.2" }
//
// The same source from a git registry, added with
// vela crate registry add myorg-git --git https://github.com/myorg/defs.git:
// source: { name: "aws-s3-defs", registry: "myorg-git", version: "~1.5.0" }   // tag aws-s3-defs-1.5.x
//
// The `~` (patch-compatible) range is recommended for production _version.cue files.
// It permits patch-level fixes without operator intervention while requiring an explicit
// file edit to accept a new minor version. Exact pins are appropriate for environments
// where any unreviewed update is unacceptable.

// example is read only by vela def test: the parameters (and hub facts) under
// which this line installs, for a line that is off by default.
example: parameter: platformVersion: "v2"
```

`system` replaces the earlier `minKubeVelaVersion`: `system: vela: ">=1.11.0"` says the same, and the line's `system` adds to the crate's.

Each API line declares its own `source`, allowing v1 and v2 to ship from independent artifacts with decoupled release cycles. If `source` is absent, the line's definitions are the files in its `definitions/` directory; with both, the module's definitions install after the files.

When a semver range is specified, the render resolves it against the registry's published versions and fetches the highest matching one, listing them again at most once every 10 minutes per registry, name and range. The crate's Application records each line's source in the `crates.oam.dev/line-sources` annotation, with the resolved version, the range and the revision read (`{"v1":{"name":"aws-s3-defs","version":"1.5.3","range":"~1.5.0","revision":"1.5.3@sha256:..."}}`), and where the crate itself was read in `crates.oam.dev/origin`; the `vela-app` source reports both. This is how 1.12 records a resolution; the `AddonCrateLineStatus.resolvedSourceVersion` status field (see the API Changes section) is planned for a later release. This means a crate author can publish patch releases independently and addons that declare a compatible range will pick them up automatically, without an addon rollout. A range that matches nothing fails the render, and what is installed stays.

## Cluster Context

> **Design exploration (not yet accepted):** [Design 04: Cluster Context](./design/04-cluster-context.md) proposes injecting the target cluster's labels/annotations into the CUE context as the baseline (`context.cluster.labels[...]`), with a richer `Config`-based schema as a stretch goal that *merges with* those labels later. It also flags a blocking prerequisite (the local hub has no cluster-metadata entry today). Neither is in 1.12; see [Platform-supplied context](#platform-supplied-context-planned) below.

A crate's `enabled` expressions (`_crate.cue` and `_version.cue`) are evaluated when the crate renders, on the hub. They read the crate's own parameters, a small context the render injects, and the cluster itself through the read-only `vela/kube` package. They never read the parameters or identity of an addon installing the crate, so a crate behaves the same whoever installs it.

### Context Schema

```cue
// The crate's own parameters: the values the installer passed, over the
// defaults _crate.cue declares.
parameter: {}

context: {
	crate:      {name: "aws-s3", version: "1.0.0"}
	namespace:  "platform"   // where the definitions install
	apiVersion: "v2"         // _version.cue only
	cluster: {
		kubernetesVersion: {major: 1, minor: 31, gitVersion: "v1.31.4"}
		velaVersion: "v1.12.0"
	}
}
```

A condition may read only `parameter` and `context`, and import only `vela/kube`; anything else is refused when the crate is parsed, as is a `parameter.<path>` that `_crate.cue` doesn't declare. Requirements on the KubeVela or Kubernetes version that should refuse an install, rather than leave a line out, belong in `system`. Whether the cluster serves an API is not something a condition reads, since what a hub can discover of its spokes narrows as permissions do: `system.apis` is refused, and a crate takes it as a parameter its installer sets.

### Gating an API Line on Platform Version

A common use case is gating an API line on the platform team's own versioning (for example, a `v2` API line that depends on a newer Crossplane composition model that was only rolled out on some clusters). The crate declares the switch as a parameter:

```cue
// crates/aws-s3/_crate.cue
crate:   "aws-s3"
version: "1.0.0"
parameter: platformVersion: *"v1" | "v2"

// crates/aws-s3/v2/_version.cue
apiVersion: "v2"
// v2 line requires platformVersion v2 - earlier clusters stay on v1
enabled: parameter.platformVersion == "v2"
```

and the install passes it:

```yaml
components:
  - name: aws-s3
    type: crate
    properties:
      registry: org-crates
      version: ~1.0.0
      parameters:
        platformVersion: v2
```

Changing `platformVersion` and re-applying enables the `v2` line on that cluster; clusters installed with `v1` see only the `v1` line. This gives platform teams a clean mechanism for staged capability rollout without touching crate versions.

### Reading the Cluster

Where the deciding fact is on the cluster, a condition reads it with `vela/kube`, read only:

```cue
// crates/aws-s3/v2/_version.cue
import "vela/kube"

apiVersion: "v2"
_compositions: kube.#Get & {$params: resource: {
	apiVersion: "apiextensions.k8s.io/v1"
	kind:       "CustomResourceDefinition"
	metadata: name: "compositions.apiextensions.crossplane.io"
}}
enabled: _compositions.$returns != _|_
```

The read is against the hub, where the crate renders and its definitions install.

### Platform-supplied context (planned)

> **Not in 1.12, planned.** 1.12 has no `cluster-context-schema` ConfigTemplate, no `pkg/clustercontext`, and no `context.provider`, `context.region` or other platform-supplied keys. The design below is the target, alongside Design 04's cluster labels.

KubeVela would ship a built-in `ConfigTemplate`, `cluster-context-schema`, with well-known fields (`provider`, `region`, `kubeVersion`, `platformVersion`) and an open extension for any other primitive value. Platform teams create `Config` resources in `vela-system` from it, labelled `addon.oam.dev/cluster-context: "true"`; they are merged in creation order, later ones overriding earlier ones on a key conflict, and injected as `context.*`:

```yaml
apiVersion: core.oam.dev/v1alpha1
kind: Config
metadata:
  name: cluster-context
  namespace: vela-system
  labels:
    addon.oam.dev/cluster-context: "true"
spec:
  template: cluster-context-schema
  config:
    provider: aws
    region: us-east-1
    platformVersion: "v2"
    crossplaneInstalled: true
```

Crate expressions would then read them directly (`enabled: context.provider == "aws"`). A crate would declare the keys it depends on in `_crate.cue`, `context: required: ["provider", "accountId", "region"]`, and an install missing one would fail naming them, rather than with a CUE evaluation error deep in the render. The discovery and merge would sit in a public package (`pkg/clustercontext`, `ResolveClusterContext`) shared by every controller that needs it. Injected keys would take precedence: a `Config` could not override `context.crate`, `context.namespace`, `context.apiVersion` or `context.cluster`. Values could be populated statically at bootstrap, or by a `WorkflowRun` or Application workflow that reads the cluster and writes the `Config`.

> **Cross-KEP note:** this `Config`-based context is consistent with the cluster metadata model proposed in the Cluster Infrastructure KEP. As that KEP matures, the `ClusterController` may auto-populate the standard `cluster-context` Config from `Cluster` CR status.

## API Line Deprecation

> **Design exploration (not yet accepted):** [KEP-2.13 Design 03](../2.13-addons/design/03-cuex-components-instead-of-crs.md) proposes implementing deprecation as a reusable **garbage-collect / retention policy** enhancement (retain-and-mark-deprecated instead of delete) rather than controller-specific logic, so the capability is available to any Application. The deprecation lifecycle described here remains the baseline; the policy-based mechanism is under evaluation.

### Deprecation Detection

A line enters the deprecation lifecycle under two conditions:

**1. Line removed from a new addon version:** on each addon upgrade (version bump in the `Addon` CR):

1. Scan `_version.cue` files in the new addon version to determine the set of API lines present
2. Diff against the previous installed version's line set (recorded in Addon CR status)
3. Any line present in the previous version but absent from the new version is marked deprecated

**2. `enabled` evaluates to false:** when the cluster context changes such that a previously-enabled line's `enabled` expression now returns `false` (e.g. `platformVersion` downgraded, provider changed), the line enters the same deprecation lifecycle as a removed line. It is not removed immediately.

In both cases, deprecated definitions remain fully functional; Applications pinned to them continue to work. Deprecation surfaces as a warning condition on the Addon CR. This ensures that a cluster context change never silently breaks running Applications.

> **1.12 implementation note:** 1.12 deprecates a line when the addon installing it leaves it out while Applications use it, through a `metadata.cue` line selection ([KEP-2.33](../2.33-conditional-addons/README.md)) on an upgrade or a change of parameters. The lines are recorded on the crate's Application (`crates.oam.dev/lines`) and in the addon's recorded plan (`addons.oam.dev/plan`), not in `Addon` CR status, and `vela addon status <addon>` lists the deprecated definitions with the Applications using each. The Addon CR condition is planned, with [`AddonCrateStatus`](#addoncratestatus-types).

```mermaid
stateDiagram-v2
    [*] --> Introduced: API line
    state "enabled?" <<choice>>
    Introduced --> enabled?
    enabled? --> Active: true
    enabled? --> Inactive: false
    Inactive --> Active: enabled evaluates to true
    Active --> Deprecated: Line removed
    Active --> Deprecated: enabled=false
    Deprecated --> Active: enabled=true
    Deprecated --> Removed: Explicit removal action (future KEP)
    Removed --> [*]
```

The two deprecation paths have different reversiblity: `disabled-by-context` deprecation is reversible; if the cluster context changes such that `enabled` evaluates to `true` again (e.g. provider restored, `platformVersion` upgraded), the line transitions back to Active on the next reconcile. `line-removed` deprecation is one-way; the line is absent from the addon source and cannot reactivate without a new addon version that restores it.

### Admission Gate for Deprecated Lines

A deprecated definition stays on the cluster while any Application uses it. Existing Applications that reference a deprecated definition continue to work unchanged.

The admission webhook refuses a **new** use of a deprecated definition: one the stored Application did not already have.

```
spec.components[0].type: Forbidden: component type aws-s3/v1/bucket is deprecated: aws@1.3.0, as it is
enabled now, no longer installs it; to use it anyway, list it in the app.oam.dev/allow-deprecated annotation
```

| Case | Admission |
| --- | --- |
| The stored Application already used it | Admitted, with a warning |
| The Application lists it in `app.oam.dev/allow-deprecated` (comma separated, as written in `type` or by installed name) | Admitted, with a warning |
| The definition carries `definition.oam.dev/permit-deprecated-usage: "true"` | Admitted, with a warning |
| Any other new use | Refused |

`app.oam.dev/allow-deprecated` is an escape hatch, per definition rather than for everything, for teams that need time to migrate, and is expected to be a temporary measure.

**Removal once unused.** A crate line, or a member of one, kept only because Applications use it is removed automatically once none does: the addon's next upgrade stops rendering it into the crate's Application, which collects it with its auxiliary resources. A definition from an addon's own `definitions/` that an upgrade deprecated stays, deprecated, until it is deleted by hand.

### Explicit Removal

Auxiliary resources (Compositions, XRDs, ResourceGraphDefinitions) must be removed together with their definitions: deleting them while deprecated definitions remain on the cluster would break any existing Claims or workloads that the deprecated definitions still provision. For a crate line, the crate's Application removes both together.

To stop a definition being used before its users have moved, an operator labels it `definition.oam.dev/retired: "true"`: admission refuses every new use, and an Application already using it stops reconciling until it moves off, with a warning saying so.

`vela addon status <addon>` lists what each upgrade deprecated, with the Applications still using it, which is the pre-deletion check:

```
Deprecated crate definitions (kept while in use; the next upgrade removes them once unused):
  ComponentDefinition aws-s3/v1/bucket: left out by aws@1.3.0, used by production/data-processing, staging/batch-jobs
```

Dedicated CLI commands, `WorkflowStepDefinition` resources, and a formal removal API are out of scope for the initial delivery and will be addressed in a follow-on KEP.

## API Line Parameter Schema Check

> **Not in 1.12, planned.** The admission check, the `--api-line-contract-policy` flag, the `BreakingChangeDetected` condition and the `definition.oam.dev/allow-breaking-change` annotation below are not built. The same comparison run before publish, `vela crate validate --check-breaking` (see [CLI Commands](#cli-commands)), is planned for 1.13.

When a definition with `spec.apiVersion` set is updated (whether by a crate install, `kubectl apply`, or any other means), the admission webhook can perform a best-effort check for obvious breaking changes to the `parameter:` input schema. This is a static AST-level comparison and does not constitute a full API compatibility guarantee. Changes to the definition's template body, auxiliary resources (Compositions, ResourceGraphDefinitions), or output schema are outside the scope of this check and are not detected.

The check fires when the existing definition has `spec.apiVersion` set and the incoming update preserves the same `spec.apiVersion` value. Cross-line updates (changing `spec.apiVersion`) are never checked; introducing a new API line is the intended mechanism for breaking changes. 

### Policy Flag

Contract validation is controlled by a cluster-level feature flag set on the KubeVela controller:

```
--api-line-contract-policy=disabled|warn|reject
```

| Mode | Behaviour | Recommended for |
|---|---|---|
| `disabled` | No check performed | Default; teams exploring the API versioning model |
| `warn` | Obvious parameter schema breakage is surfaced as a `BreakingChangeDetected` condition on the definition, but the apply proceeds | Teams who want a safety signal while iterating; does not replace review of template body and auxiliary changes |
| `reject` | Obvious parameter schema breakage causes the webhook to hard-reject the update | Teams who want a hard gate on input schema changes; note that template body and auxiliary changes are not covered |

The default is `disabled` so that teams adopting `spec.apiVersion` incrementally are not immediately blocked. The graduation path is `disabled` → `warn` → `reject` as confidence grows.

```mermaid
flowchart TD
    A([Definition UPDATE]) --> B{"spec.apiVersion set<br/>on existing object?"}
    B -->|No - legacy definition| Allow([Allow])
    B -->|Yes| C{apiVersion changing?}
    C -->|Yes - new API line| Allow
    C -->|No - same line| D{--api-line-contract-policy?}
    D -->|disabled| Allow
    D -->|warn or reject| E["Compare CUE parameter blocks<br/>field-by-field"]
    E --> F{Breaking change detected?}
    F -->|No| Allow
    F -->|Yes| G{"allow-breaking-change<br/>annotation present?"}
    G -->|Yes| Allow
    G -->|No + warn| H(["Allow + surface<br/>BreakingChangeDetected condition"])
    G -->|No + reject| I([Reject: introduce a new API line])
```

### Breaking vs Non-Breaking Changes

The following categories are inspired by the [Kubernetes API compatibility guidelines](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api_changes.md), adapted for CUE `parameter:` blocks. They cover only the parameter input schema (not runtime behaviour, output schema, or auxiliary resource changes, which are outside the scope of static schema comparison).

| Change | Classification | Reason |
|---|---|---|
| Field removed | **Breaking** | Existing Applications referencing the field break |
| Optional → mandatory (`field?` → `field`) | **Breaking** | Applications that omitted the field now fail validation |
| New mandatory field added (no `?`, no default) | **Breaking** | Existing Applications do not supply the field |
| Type narrowed (`string \| int` → `string`) | **Breaking** | Applications passing the removed type break |
| Disjunction value removed (`"a" \| "b"` → `"a"`) | **Breaking** | Applications using the removed value break |
| Constraint tightened (`string` → `string & =~"^v[0-9]+"`) | **Breaking** | Existing values that don't match the new constraint break |
| Default removed from previously-defaulted field | **Breaking** | Applications relying on the default now get no value |
| Default value changed (`*"a"` → `*"b"`) | **Breaking** | Silent behaviour change for Applications that rely on the default (treated as breaking even though existing values remain valid) |
| New optional field added | Non-breaking | Existing Applications simply don't supply it |
| Type widened (`string` → `string \| int`) | Non-breaking | Existing values remain valid |
| Disjunction value added (`"a"` → `"a" \| "b"`) | Non-breaking | More permissive than before |
| Constraint loosened (`string & =~"^v[0-9]+"` → `string`) | Non-breaking | Previously valid values remain valid; more values now accepted |
| Default added to previously undefaulted field | Non-breaking | More permissive than before |
| Field description or label changed | Non-breaking | No schema effect |

The webhook compares the CUE AST of the `parameter:` block from the existing definition against the incoming one. Field presence, optionality markers (`?`), type constraints, and default values are compared field-by-field. The check is best-effort: complex or computed CUE constraints that cannot be compared structurally at the AST level may produce false negatives (a real breaking change not detected) or false positives (an equivalent rewrite flagged as breaking). A clean result means no obvious structural breakage was detected; it is not a guarantee of full compatibility.

### Error Message (reject mode)

```
definition "aws-s3-v1-bucket" (apiVersion: v1): breaking parameter change detected
  - field "encryptionKey" changed from optional to mandatory
  - field "region" removed
If this change is intentional, introduce a new API line (v2) instead of modifying v1.
To override for this apply, set annotation definition.oam.dev/allow-breaking-change: "true".
```

### Per-Apply Bypass Annotation

```yaml
annotations:
  definition.oam.dev/allow-breaking-change: "true"
```

Bypasses the check for that specific apply operation regardless of the cluster-wide policy. It is not persisted; it must be re-supplied on each apply that would otherwise be rejected. The expected long-term path for genuine breaking changes is a new API line, not repeated use of this annotation.

### Implementation Location

Validation steps in the X-Definition validating webhook handlers (`pkg/webhook/core.oam.dev/v1beta1/`), the first two built in 1.12:

1. **`spec.apiVersion` format** (`CREATE` and `UPDATE`): the CRD schema enforces `^v\d+(alpha\d+|beta\d+)?$`, so a bad value never reaches the webhook. Rejection is unconditional (no bypass annotation).
2. **Identity** (`CREATE` and `UPDATE`, `ValidateDefinitionIdentity` in `pkg/webhook/utils`): `spec.crate` and `spec.apiVersion` are set together or not at all, `spec.crate` is a DNS-1123 label, and with both set the `definition.oam.dev/crate-full-name` annotation must start with `{crate}-{apiVersion}-`, `metadata.name` must be the name derived from it, and the three identity labels must match. Without them, none of the crate labels or the annotation may be set. A crate install always produces a consistent identity; this check is a safety net for hand-written definitions. On rejection the message names the value expected (`metadata.name "bucket" must be "aws-s3-v1-bucket", ...`). Mutating webhooks cannot change `metadata.name`, so rejection with the expected name is the only available mechanism.
3. **Parameter contract check** (`UPDATE`, planned): when the existing object has `spec.apiVersion` set and the incoming update preserves the same value, compare the CUE `parameter:` block from `spec.schematic.cue` against the prior definition using the CUE Go API. Behaviour controlled by `--api-line-contract-policy`.

## Legacy → Crate Transition

> **Not in 1.12, planned:** deprecating the legacy-named definitions when an addon moves them into a crate (steps 1 to 3 below, and the rollback). 1.12 does not detect the move: the legacy definition goes the way of any definition an addon version stops shipping, and Applications move to the Form 3 name themselves. The coexistence of `definitions/` and `crates/` is built.

When an addon author adds a crate to an existing addon, the next install detects the
new crate structure and performs the following:

1. Installs crate-named definitions (`{crate}-{apiVersion}-{name}`) alongside the
   existing legacy-named ones.
2. Marks the legacy-named definitions as deprecated immediately, on the same reconcile
   that installs the crate-named ones. Deprecated definitions remain fully functional;
   the admission webhook blocks only **new** Applications from referencing them by the
   deprecated name directly.
3. Existing Applications continue to resolve to the legacy definition via Form 1
   exact-name GET, unless a crate definition declares it replaces it, in which case
   unpinned references are redirected to that definition (see Resolution Rules). No
   existing Application is broken by the transition.

**`definitions/` and `crates/` can coexist.** Adding `crates/` to an addon that still
has `definitions/` is supported; the install applies legacy semantics to `definitions/`
and crate semantics to `crates/` independently. This allows a
gradual migration without a flag day. However, the mixed layout is not recommended as a
permanent state; an advisory condition on the Addon CR when both directories are present
is planned.

**Consumer migration path:**

Consumers migrate at their own pace by updating their Application `type` field:

| Before | After | Notes |
|---|---|---|
| `type: bucket` | `type: aws-s3/v1/bucket` | The only form for a crate-backed definition; deterministic from first apply |

After updating `type`, the Application resolves via the crate system and the legacy
definition is no longer referenced. (Once [locks](#definition-lock-model) land,
`.status.services[i].resolvedDefinition` shows the resolved crate and apiVersion.)

**Rollback:** If the addon is reverted to a version without the crate, the
crate-named definitions are removed by the addon controller's stale-cleanup logic (per
KEP-2.13). Legacy-named definitions are restored to non-deprecated status. Applications
that had already migrated to `type: aws-s3/v1/bucket` will fail admission (the
crate-named definition no longer exists) until the addon is re-upgraded or the
Application `type` is reverted.

```bash
# Find deprecated legacy definitions with no active references, older than 7 days
vela def list-deprecated --addon aws-s3 --no-references --older-than 7d
```

### Replacing an older name

A definition may declare the older names it takes over, in its CUE header:

```cue
"kserve/v1/inference": {
	type: "component"
	replaces: ["kserve-inference"]
}
```

Each entry is a definition name or a `<crate>/<line>/<name>` reference; a pinned entry
(`@v2`) is refused. The definition carries one label per name,
`replaces.definition.oam.dev/<key>: "true"` (the name itself when it is a valid label name
of 63 characters or fewer, otherwise a stable digest of it), and the annotation
`definition.oam.dev/replaces` holding the names exactly, sorted and comma separated.
The definition webhook refuses labels and annotation that disagree.

A type not pinned to a revision follows a claim, whether or not a definition of its own name is still installed:

| Rule | Behaviour |
|---|---|
| Exact name | Used when nothing claims the type, and for a pinned type |
| Search order | Where exact names are searched: the Application's namespace, the X-definition namespace, then `vela-system`; the first namespace holding a claim decides |
| Kind | The same kind only; a component type is claimed by a ComponentDefinition or a WorkloadDefinition |
| Two claimers | Refused, naming both |
| Hops | One; what the replacement itself replaces plays no part |
| Pins | Never redirected |
| Label and annotation | Must agree; a claim found by either alone is refused, not skipped |
| Restrictions and access | Checked against the replacement |

The definition webhook keeps one name to one definition of a kind: it refuses a
definition named what a visible definition replaces, and a claim on a name a visible
definition has, unless one Application installed both, as an addon or crate upgrade and
its rollback do; while both exist, an unpinned type follows the claim. An addon or crate
upgrade keeps a dropped definition the new version replaces, deprecated, only while an
Application pinned to it exists, and collects it after. An Application whose
type resolves through a claim is said to be redirected: admission warns `type "X" is
redirected to "Y"`, the controller records a `TypeRedirected` event with the same
message and sets a `Redirected` condition (reason `TypeRedirected`) listing each redirect
by kind, removed once there is none, and a render error reads `type "X" (redirected to
"Y"): ...`. The condition is informational and never feeds `Ready`. The Application keeps
the type as written; `vela status` prints it with the redirect beside it. An addon or crate
line kept deprecated for its Applications installs without the definitions the crate's
other enabled lines replace.
With definition RBAC on, a redirect needs `get` on the replacement: admission refuses one
the requester cannot get with `type "X" is redirected to "Y", which user "U" cannot get`,
and the controller runs the same check for the user an Application records before rendering
through a redirect, failing the render with that message and marking the redirect
`(not permitted)` on the `Redirected` condition; with no user recorded it renders unchecked.

This gives the legacy to crate transition above a path that needs no edit to
Applications, as long as the replacement accepts the parameters written for the old
definition.

## Controller Detection Logic

The install determines which semantics to apply by inspecting the addon source tree
structure, once per render, before any resources are applied.

> **Not in 1.12, planned:** the Addon CR conditions below (`LegacyLayoutDetected`, `MixedLayoutDetected`, `CrateHasNoAPILines`, `OrphanedVersionFile`). In 1.12 the three layouts coexist with no condition, and the two warning cases are errors that fail the addon's load, naming the path: a directory under `crates/` with no `_crate.cue`, and a crate with no API lines. A line directory with no `_version.cue`, or one whose `definitions/` is empty without a `source` module or DefKit Go, fails the same way.

### Layout forms

An addon source tree may take one of three forms, which may coexist:

| Layout | Indicator | Semantics applied |
|---|---|---|
| **Legacy** | `definitions/` directory present | Legacy install; definitions applied by name, no crate system |
| **Inline crate** | `crates/{crate}/_crate.cue` present | Crate lifecycle; auxiliary and definitions installed per API line |
| **Imported crate** | `crates/_imports.cue` present | Crate lifecycle; definitions fetched from external OCI/Git artifact |

All three may coexist in the same addon. Legacy and crate layouts are processed
independently in the same reconcile cycle.

### Detection rules

```
1. If definitions/ is present:
     → apply legacy install semantics to all files in definitions/
     → emit Addon CR condition: LegacyLayoutDetected (advisory, not an error)
     → if crates/ is also present:
         emit Addon CR condition: MixedLayoutDetected
         (advisory - supported for migration windows; consolidate to crates/ when ready)

2. If crates/_imports.cue is present:
     → read _imports.cue as literal data (no expressions)
     → for each import entry: fetch and apply crate lifecycle (see _imports.cue Fields)

3. Read each directory directly under crates/ as a crate, from its _crate.cue:
     → for each _crate.cue found:
         read each directory beside it whose name starts with v as an API line,
         from its _version.cue
         → for each _version.cue found:
             apply crate lifecycle for this (crate, apiVersion) pair
         → if no _version.cue found under this _crate.cue:
             emit Addon CR condition: CrateHasNoAPILines (warning)
             no definitions installed for this crate

4. If a _version.cue is found with no _crate.cue in its ancestor chain
   (e.g. placed directly under crates/ without a crate subdirectory):
     → skip this _version.cue
     → emit Addon CR condition: OrphanedVersionFile (warning, identifies the path)
     → the previously installed version of this API line, if any, is left in place
       (stale cleanup applies on the next successful reconcile of the owning crate)
```

### Condition reference

| Condition | Severity | Meaning |
|---|---|---|
| `LegacyLayoutDetected` | Advisory | `definitions/` is in use; no action required but migration to `crates/` is encouraged |
| `MixedLayoutDetected` | Advisory | Both `definitions/` and `crates/` present; supported during migration |
| `CrateHasNoAPILines` | Warning | A `_crate.cue` was found but no `_version.cue` files beneath it |
| `OrphanedVersionFile` | Warning | A `_version.cue` has no `_crate.cue` in its ancestor chain; skipped |

### Directory name convention

Crate discovery scans `crates/` by convention; the directory name is explicit and
intentional. Placing `_crate.cue` or `_version.cue` files outside `crates/` is not
supported and will not be detected. Within a crate, a line is a directory whose name starts
with `v` (`v1/`, `v2alpha1/`); its `_version.cue` `apiVersion` names the line, and its
definitions sit in its `definitions/`. Every other directory at the crate's root
(`auxiliary/`, `tests/`) is not a line. The Non-Goals section entry "Mandating `crates/` as
the directory name (crate discovery is by `_version.cue` presence)" is superseded by
this rule.

## API Changes

### New Fields on Definition CRDs

See "Definition Identity" section above. `spec.crate` and `spec.apiVersion` are additive optional fields on `ComponentDefinitionSpec`, `TraitDefinitionSpec`, `WorkflowStepDefinitionSpec`, `PolicyDefinitionSpec` and `SourceDefinitionSpec`.

### Extended `type` Field on Application Component

The `type` field on `ApplicationComponent` is extended to accept 1- or 3-segment slash-separated values; a 2-segment value is refused. No new fields are added to the struct; crate scoping is expressed entirely within `type`. In a 3-segment value the middle segment must match `^v\d+(alpha\d+|beta\d+)?$` and the crate and name segments must not be empty. Traits, policies, workflow steps and sources take the same forms.

### New Fields on ApplicationRevision (authoritative lock)

> **Not in 1.12, planned**, with the [Definition Lock Model](#definition-lock-model).

The definition lock is stored in `ApplicationRevision.spec.definitionLocks`. This is the
authoritative source of truth for resolution binding. The admission webhook reads and writes
this field; nothing else does. `Application.status` is a derived, read-only projection
computed from this field and carries no binding authority; clearing status has no effect
on resolution.

```go
// ComponentDefinitionLock holds the resolved canonical identity for one component.
// Added as []ComponentDefinitionLock to ApplicationRevisionSpec.
// Written by the admission webhook at first admission of a Form 3 reference: the
// canonical triple derived from the type string, as a baseline for immutability
// enforcement - crate and name must match on all future admissions.
// Never written at reconcile time.
// On subsequent admissions the webhook reads this field to enforce immutability
// (crate and name cannot change).
type ComponentDefinitionLock struct {
    // ComponentName is the Application component this lock applies to.
    ComponentName string `json:"componentName"`
    // ResolvedDefinition is the canonical identity locked at admission.
    // Absent for legacy non-crate components (Form 1 exact-name match).
    // Once set, Crate and Type are immutable for the lifetime of this reference.
    // Only APIVersion may change, via an explicit type string update (API line migration).
    ResolvedDefinition *ResolvedDefinitionRef `json:"resolvedDefinition,omitempty"`
}

// ResolvedDefinitionRef is the canonical triple {crate}/{apiVersion}/{type}.
// This is the only representation used for binding decisions - it is not derived
// from runtime state after first admission.
type ResolvedDefinitionRef struct {
    // Crate is the crate identifier. e.g. "aws-s3"
    // Immutable once set - changing the crate means a different contract.
    Crate string `json:"crate"`
    // APIVersion is the API line. e.g. "v1"
    // The only field that may change, via an explicit type string update.
    APIVersion string `json:"apiVersion"`
    // Type is the bare definition name. e.g. "bucket"
    // Immutable once set - changing the type name means a different contract.
    Type string `json:"type"`
    // FullyQualifiedName is the derived CR name, for human readability only.
    // e.g. "aws-s3-v1-bucket"
    // Derive programmatically from Crate+APIVersion+Type; do not parse this field.
    FullyQualifiedName string `json:"fullyQualifiedName,omitempty"`
}
```

### New Fields on Application Component Status (read-only projection)

> **Not in 1.12, planned**, with the lock it projects.

Two fields are added to the per-component entry in `.status.services[]`. These are
populated by the controller as a convenience projection from the `ApplicationRevision`
lock; they have no binding authority and must not be used for resolution decisions.
To reset the binding, remove the `ComponentDefinitionLock` entry from the
`ApplicationRevision`; clearing these status fields alone has no effect.

```go
// Added to the existing ApplicationComponentStatus struct.

// ResolvedType is the bare definition name resolved for this component.
// Set for all resolution paths including legacy.
// e.g. "bucket" (from any of: type: bucket, type: v1/bucket, type: aws-s3/v1/bucket)
// Read-only projection - do not use for binding decisions.
ResolvedType string `json:"resolvedType,omitempty"`

// ResolvedDefinition is a read-only projection of the canonical triple from the
// ApplicationRevision lock. Present for all crate-backed components; absent for
// legacy non-crate definitions. Mutations to this field are ignored - update the
// ApplicationRevision lock entry to change resolution binding.
ResolvedDefinition *ResolvedDefinitionRef `json:"resolvedDefinition,omitempty"`
```

| Form | `resolvedType` | `resolvedDefinition` | Notes |
|---|---|---|---|
| Form 3 `aws-s3/v1/bucket` | `"bucket"` | `{crate, apiVersion, type, fullyQualifiedName}` | Populated directly from type string; no selector |
| Form 1 `bucket` | `"bucket"` | absent | Legacy exact-name match; outside crate system |

> **Note:** If the matched definition has `spec.crate` set, admission is rejected; this is a model mismatch, not a Form 1 behaviour. Form 1 is only valid for non-crate definitions.

### Label and Annotation Constants

```go
// apis/types/types.go: a definition's crate identity, and what a crate's
// Application records.
const (
    LabelDefinitionName            = "definition.oam.dev/name"
    LabelDefinitionCrate           = "definition.oam.dev/crate"
    LabelDefinitionCrateAPIVersion = "definition.oam.dev/crate-api-version"
    AnnoDefinitionCrateFullName    = "definition.oam.dev/crate-full-name"

    // On the crate's owned Application only.
    AnnoCrateVersion     = "crates.oam.dev/version"      // the crate version installed
    AnnoCrateLines       = "crates.oam.dev/lines"        // {"v1":false,"v2":true}
    AnnoCrateLineSources = "crates.oam.dev/line-sources" // each line's module, version, range, revision
    AnnoCrateOrigin      = "crates.oam.dev/origin"       // where the crate itself was read
)

// pkg/crate: on a published crate's OCI manifest.
const (
    AnnotationCrate          = "crates.oam.dev/crate"           // the crate name
    AnnotationPublishedLines = "crates.oam.dev/published-lines" // every line, comma-separated
    AnnotationEnabledLines   = "crates.oam.dev/enabled-lines"   // the lines not switched off by a literal enabled: false
)
```

`definition.oam.dev/` keys sit on definitions; `crates.oam.dev/` keys on the crate's Application and its published artifact. 1.12.0-alpha.3 wrote the installed version as `definition.oam.dev/crate-version`, which is still read until v1.13.

The crate's Application also sets its own `app.oam.dev/publishVersion`, `crate-<name>-<version>-<hash8 of its spec>`: the same on every render of one spec and new when the spec changes. A rendered Application keeps the publishVersion it sets rather than inheriting the installing Application's, which would pin it to its first spec and leave both reporting one workflow revision.

```go
// pkg/oam: a definition's lifecycle, read with oam.LifecycleOf.
const (
    LabelDefinitionDeprecated            = "definition.oam.dev/deprecated"
    LabelDefinitionDeprecatedCustom      = "custom.definition.oam.dev/deprecated" // older spelling, same mark
    LabelDefinitionPermitDeprecatedUsage = "definition.oam.dev/permit-deprecated-usage"
    LabelDefinitionRetired               = "definition.oam.dev/retired"
    AnnotationDefinitionDeprecatedBy     = "definition.oam.dev/deprecated-by" // addon:<addon>@<version> | crate:<crate>@<version>
    AnnotationAllowDeprecated            = "app.oam.dev/allow-deprecated" // on an Application
    AnnotationAddonPlan                  = "addons.oam.dev/plan"          // on an addon's Application
    AnnotationPlacement                  = "resource.oam.dev/placement"   // hub | runtime
)
```

`pkg/crate/naming` keeps its own copies of the identity keys (`LabelCrateKey`, `LabelAPIVersionKey`, `LabelNameKey`, `AnnoFullNameKey`) for code that can't import `apis/types`.

### AddonCrateStatus Types

> **Not in 1.12, planned.** 1.12 records a crate's lines and sources as annotations on its Application (above) and the addon's selection in its recorded plan; no Addon CR status type exists yet.

```go
type AddonCrateStatus struct {
    Crate string                 `json:"crate"`
    Lines  []AddonCrateLineStatus `json:"lines,omitempty"`
}

type AddonCrateLineStatus struct {
    APIVersion  string `json:"apiVersion"`
    // Enabled reflects the current evaluation of the _version.cue enabled expression.
    // When this transitions from true to false, the line enters the deprecation lifecycle
    // (Deprecated is set to true) rather than being removed immediately.
    Enabled     bool   `json:"enabled"`
    // Deprecated is true when the line is absent from the current addon version or
    // enabled has evaluated to false. Deprecated lines remain on the cluster
    // indefinitely; they are never removed automatically. New Applications are
    // blocked from referencing them by the admission webhook.
    Deprecated  bool   `json:"deprecated"`
    // DeprecationReason records why the line was deprecated: "line-removed" or "disabled-by-context".
    // "disabled-by-context" deprecation is reversible - if enabled evaluates to true again on a
    // subsequent reconcile, Deprecated is cleared and the line returns to Active.
    // "line-removed" is one-way - the line is absent from the current addon source.
    DeprecationReason string `json:"deprecationReason,omitempty"`
    // ResolvedSourceVersion is the concrete version the controller resolved the
    // _version.cue source.version range to on the last reconcile.
    // Empty when source is inline (no registry reference).
    // Planned: 1.12 records the resolution in the crate Application's
    // crates.oam.dev/line-sources annotation instead.
    ResolvedSourceVersion string `json:"resolvedSourceVersion,omitempty"`
    Message               string `json:"message,omitempty"`
}
```

## Built-in `vela` Crate

> **Not in 1.12, planned.** 1.12's built-in definitions are not a crate, and the name `vela` is not reserved: nothing refuses a crate named `vela` yet.

KubeVela ships its own built-in definitions (the `addon` component type, built-in workflow step types, and other core capability definitions) as a reserved crate named `vela`. These definitions follow the same crate identity model and versioning convention as addon-delivered crates.

The `vela` crate is distinguished from addon-delivered crates in one way: it is bundled with the KubeVela controller image and installed during controller startup, not by the addon controller. It does not have a registry entry and cannot be managed via an `Addon` CR.

Built-in definition naming follows the same convention:

| Crate | Definition | API Version | Installed Name |
|---|---|---|---|
| `vela` | `addon` | `v1` | `vela-v1-addon` |
| `vela` | `apply-once` | `v1` | `vela-v1-apply-once` |
| `vela` | `webservice` | `v1` | `vela-v1-webservice` |

Applications reference built-in definitions using the same type reference syntax. The fully qualified form (`type: vela/v1/addon`) is always safe and recommended for any version-controlled manifest. The unqualified form (`type: addon`) follows Form 1 resolution rules; it is convenient for interactive use but is cluster-state-dependent and not a stable contract.

The `vela` crate name is reserved; addon authors may not ship a crate named `vela`. The admission webhook rejects `Addon` CRs or addon source trees with `crate: "vela"` set in `_crate.cue`.

Built-in API lines are versioned independently of the KubeVela release version. A KubeVela v2.1 release may ship `vela-v1-addon` unchanged while introducing `vela-v2-webservice`. The deprecation lifecycle for built-in API lines follows the same rules as addon-delivered lines; deprecated definitions remain on the cluster, new Applications are blocked from referencing them, and removal is an explicit action. For built-in lines, removal requires a KubeVela controller upgrade rather than an addon upgrade.

## Crate Developer Workflow

Crates are independently versioned artifacts. The `vela crate` CLI subcommand covers the full lifecycle from local development through registry publication.

### Versioning Hierarchy

Three independent versioning axes operate at different cadences:

| Level | Mechanism | Author | Cadence |
|---|---|---|---|
| **Definition** | `spec.version` / DefinitionRevision (e.g. `-v3`) | KubeVela (automatic) | Every definition update |
| **Crate** | OCI/git tag from `_crate.cue version` | crate author | API patch/minor releases, independent of addon |
| **Addon** | Addon semver (`Addon CR spec.version`) | platform team | Infrastructure changes, composition overhauls |

This separation means a crate author can publish a new definition patch (`aws-s3-defs` 1.5.3) and every crate whose `_version.cue` `source` declares `version: "~1.5.0"` picks it up on its next render; no addon rollout required. Larger changes that need infrastructure updates (new Crossplane provider, updated CRDs) flow through an addon version bump instead.

### CLI Commands

**Starting a crate:**

```bash
# Lay out a crate: _crate.cue, v1/_version.cue, v1/definitions/
vela crate init aws-s3

# A DefKit crate: a Go module, each line a defkit package
vela crate init aws-s3 --type defkit --go-module github.com/myorg/aws-s3
```

**Deploying a published crate to the current cluster:**

```bash
# Install the highest published version from the default registry
vela crate deploy aws-s3

# From a named registry, a version range, into a namespace
vela crate deploy aws-s3 --registry org-crates --version ~1.5.0 -n platform

# Print the Application instead of applying it, for GitOps
vela crate deploy aws-s3 --dry-run > aws-s3-crate.yaml

# Put the crate's runtime objects on managed clusters; hub objects and definitions stay local
vela crate deploy aws-s3 --clusters spoke-a,spoke-b
vela crate deploy aws-s3 --cluster-selector tier=runtime --allow-empty

# Set the parameters the crate's enabled conditions read
vela crate deploy aws-s3 --set major=2

# Only the v1 line, and only its definitions
vela crate deploy aws-s3 --line v1 --no-auxiliary
```

`vela crate deploy` writes an Application with one `type: crate` component, applies it, and reports each install tier as it becomes healthy, following the crate's installation ordering. It needs the `EnableCrateComponent` gate on the cluster.

`--line v1` installs that line and leaves every other one out; the crate still decides whether v1 itself installs, and a line Applications use stays, deprecated, as it does for an addon. `--no-auxiliary` installs the definitions without the auxiliary resources, for a cluster that already has what they need. It is refused while the crate has auxiliary resources installed, since leaving their tiers out would delete them.

**Deploying a crate from its directory:**

```bash
# Render the crate on this machine and install it, with no registry
vela crate deploy ./aws-s3

# Print the Application instead of applying it
vela crate deploy ./aws-s3 --line v1 --dry-run
```

A crate directory is the inner loop: change a definition, deploy again, and the same Application is updated in place. The CLI renders the crate as it renders an addon's inline crate, compiling DefKit lines locally and fetching the modules its lines name from the crate registries (`--registry` picks the default one), and decides its lines over `--set` and `--line` as the registry render does. The Application it applies is the one a registry deploy writes, `crate-<name>-deploy`, but its component is a `k8s-objects` one holding the rendered `crate-<name>` Application, so it needs neither a registry nor the `EnableCrateComponent` gate. The crate records where it was read as the registry `local` (`definition.oam.dev/crate-source`, shown by `vela crate describe`), as a local addon does. A later registry deploy of the same crate into the same namespace updates the same Application and takes it over in place, and a local deploy over a registry one does the same; what Applications use of a line either one leaves out is kept, deprecated, either way. Installing it from an addon too is refused, as for any crate already installed.

**Validation:**

> **Not in 1.12, planned for 1.13:** `vela crate validate` and `--check-breaking`. In 1.12, `vela crate publish` and `vela def test` check a crate before it is published.

```bash
# Validate CUE syntax, _crate.cue and _version.cue fields, and naming conventions
vela crate validate ./aws-s3

# Check for breaking parameter changes against the previously published version
# (reads version from _crate.cue, fetches prior tag from the registry)
vela crate validate ./aws-s3 --check-breaking --registry ghcr.io/myorg

# Check against an explicit version
vela crate validate ./aws-s3 --check-breaking --against ghcr.io/myorg/aws-s3-crate:v1.4.0
```

`--check-breaking` runs the same contract check as the admission webhook (see API Line Contract Validation) locally before publish, comparing `parameter:` blocks field-by-field across all API lines.

**Publishing to a registry:**

```bash
# Publish to the configured default registry - version tag read from _crate.cue
vela crate publish ./aws-s3

# Publish to a named registry
vela crate publish ./aws-s3 --registry org-crates

# Publish straight to an OCI repository prefix
vela crate publish ./aws-s3 ghcr.io/myorg/crates

# Override the version tag (e.g. for release candidates); --force republishes over it
vela crate publish ./aws-s3 --registry org-crates --version 1.5.3-rc1 --force

# Dry-run - show the target, the tag and the annotations without pushing
vela crate publish ./aws-s3 --registry org-crates --dry-run

# Publish a definition module a line names as its source
vela def publish-module ./aws-s3-defs --name aws-s3-defs --version 1.5.3 --registry org-crates
```

`vela crate publish` validates the crate and packages the directory (`_crate.cue`, each line's `_version.cue`, `definitions/` and `auxiliary/`) as an OCI artifact, pushed under the version tag from `_crate.cue`. The tag must be a valid semver string, and a published version is immutable: change the crate, bump `version`, publish again. Test files (`*_test.cue`, and the crate's top-level `tests/`) stay with the source. A DefKit crate has each line's Go compiled to CUE first and is published as an ordinary CUE crate, without its Go.

`vela crate publish` pushes to OCI registries and ChartMuseum chart repositories. Publishing to a git registry is tagging the repository (`aws-s3-1.5.3`, or `v1.5.3` with `--tag-format 'v{version}'`); there is no `--git` flag.

**Registries and private registry authentication:** crate registries are their own configuration, kept in the `vela-crate-registry` ConfigMap in vela-system with a Secret per registry for credentials, and managed with `vela crate registry add | update | list | get | delete`. An OCI registry takes `--username` and `--password-stdin` (or the docker credential chain when unset); a git registry takes `--token-stdin`. `vela crate publish` also takes `--username` and `--password-stdin` for a one-off push.

**Inspecting installed crates:**

```bash
# List all crates installed in the current cluster
vela crate list

# Show resolved source versions for all lines
vela crate list --show-versions

# Show details for a specific crate including resolved source version per line
vela crate describe aws-s3
```

### Addon as Crate Consumer

An addon's inline crate can take a line's definitions from a published definition module, named in `_version.cue` with a semver range. When it does, the line needs no definition files of its own; they are fetched from the module when the crate renders:

```
my-platform-addon/
  metadata.yaml
  resources/              # Crossplane operator, provider configs
  crates/
    aws-s3/
      _crate.cue          # crate: "aws-s3", version: "1.0.0"
      v1/
        _version.cue      # source names the published aws-s3-defs module
      v2/
        _version.cue
```

```cue
// crates/aws-s3/v1/_version.cue in the addon
apiVersion: "v1"
source: {
	name:     "aws-s3-defs"
	registry: "myorg-crates"
	version:  "~1.5.0" // auto-update within 1.5.x; a jump to 1.6.x requires updating this file
}
```

The inline crate's `_crate.cue` still carries a `version`, every crate does; it versions the crate as the addon ships it. The addon controls *which range* each line tracks in its `source`; the module's author controls what is published within that range. To take a whole published crate instead, the addon imports it in `crates/_imports.cue`.

Alternatively, addons can keep definition files in the line's `definitions/` without publishing to a registry; the `source` block is optional. Publishing as a separate crate artifact is a choice, not a requirement.

The semver range governs non-breaking updates only. Breaking API changes always require a new API line (`v2/`) regardless of the range; the range cannot cross a breaking boundary because breaking changes mandate a new `apiVersion`.

### Testing

Crates and addons are tested with `vela def test`, the same command that tests definitions, offline:

```bash
# Every line of a crate, and its own tests
vela def test ./crates/aws-s3

# An addon, its inline crates included
vela def test ./my-platform-addon
```

| What | How |
| --- | --- |
| Every line installs | Without a case, each line of every crate found (a directory with a `_crate.cue`) must install with every definition stamped with its crate identity, under the crate's default parameters, or under the line's `example` in `_version.cue` for a line off by default. A line off by default with no `example` fails. |
| A crate install | A `#CrateRender` case renders the crate as installing it would, for given `parameter` and hub `facts` (`vela`, `kubernetes`, `featureGates`), and asserts on the lines installed and the crate's Application. A requirement the facts don't meet fails it, as the install would. |
| A crate's definitions | A case names a definition as an Application does, `aws-s3/v1/bucket`, and renders it under its installed name, `aws-s3-v1-bucket`. |
| An addon | `#AddonRender` renders an addon as enabling it would; each scenario of a conditional addon ([KEP-2.33](../2.33-conditional-addons/README.md)) is checked under its example. |

A line whose `source` names a module fetches it from the crate registries of the current cluster; `--offline` fetches none. DefKit lines are compiled on the machine running the tests. Checking that auxiliary resources apply and the ordering holds on a live cluster stays with e2e tests and `vela crate deploy` against a development cluster; `vela crate validate --check-breaking`, planned for 1.13, adds the pre-publish contract check.

## Control File Reference

A summary of the three control files, the fields each accepts, and the context available to each. `_imports.cue` is literal data; `_crate.cue` and `_version.cue` may carry one expression each, `enabled`, evaluated when the crate renders. Every other field in them must be a literal.

### Available Context

For `enabled` in `_crate.cue` and `_version.cue`:

| Key | Source | Description |
|-----|--------|-------------|
| `parameter.*` | The installer, over `_crate.cue`'s `parameter` defaults | The crate's own parameters; only declared paths may be read |
| `context.crate` | Injected | `{name, version}` of the crate |
| `context.namespace` | Injected | Where the crate's definitions install |
| `context.apiVersion` | Injected | The API line (`_version.cue` only) |
| `context.cluster.kubernetesVersion` | The hub | `{major, minor, gitVersion}` |
| `context.cluster.velaVersion` | The hub | The vela-core version |
| `vela/kube` | Import | Read-only reads of the hub's objects |

A term that reads a parameter left unset (with no default) is false. Platform-supplied keys (`context.provider`, `context.region` and so on, from `cluster-context` Configs) are planned; see [Platform-supplied context](#platform-supplied-context-planned).

### `_imports.cue` - Addon crate import declarations

Read once per addon render, as literal data. Controls which external crates are installed and where.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `imports` | list | yes | List of crate import entries |
| `imports[].crate` | string | yes | Crate identifier; must match the fetched crate's `_crate.cue` `crate` field |
| `imports[].enabled` | bool | no | A literal; `false` leaves the entry out. The fetched crate's own `_crate.cue` `enabled` still applies. Defaults to `true` |
| `imports[].registry` | string | no | Name of a configured crate registry (OCI, Helm repository or git). Empty is the default registry. An `oci` or `git` address is refused |
| `imports[].version` | string | no | Exact version or semver range, resolved to the highest matching published version. Empty is the highest published |
| `imports[].modules` | map | no | `<line>: {name, version, registry?}`: a definition module installed as each line, in place of `registry` and `version` |
| `imports[].runtimeClusters` | object | no | `{clusters?, clusterLabelSelector?, allowEmpty?}` or `{fromPolicy}`: where the crate's runtime objects go. Absent, they go where the addon goes; with several topology policies, one must be named. Refused on a module import |
| `imports[].sources`, `imports[].placement` | | | The 1.12.0-alpha.3 spellings, read until v1.13 |

### `_crate.cue` - Crate identity and crate-level gate

Read once per crate render. Controls whether the entire crate (auxiliary, API lines, definitions) is installed.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `crate` | string | yes | Globally unique crate identifier, a DNS-1123 label |
| `version` | string | yes | Crate version, strict semver (`1.2.3`); the tag `vela crate publish` writes |
| `type` | string | no | `"cue"` (default) \| `"defkit"` |
| `enabled` | bool or expression | no | Gates the entire crate. If `false`, no auxiliary, API lines, or definitions are installed. Defaults to `true` |
| `parameter` | CUE schema | no | The crate's install parameters; what `enabled` may read, with defaults |
| `placement` | string | no | `"runtime"` (default) \| `"hub"`: where auxiliary objects with no mark go |
| `runtimeClusters` | object | no | `{fromPolicy}` only: the addon topology policy an inline crate's runtime objects follow. Refused by `vela crate publish` |
| `system` | object | no | `{vela?, kubernetes?, featureGates?}`; an unmet requirement refuses the install |
| `context.required` | `[string]` | no | Not in 1.12, planned: context keys that must be present before install |
| `metadata` | object | no | Not in 1.12, planned: structured organisational fields (`maintainedBy`, `stage`) |
| `labels` | object | no | Not in 1.12, planned: pass-through labels stamped on installed resources |

### `_version.cue` - API line gate and source declaration

Read once per API line per crate render. Controls whether a specific API line is installed and where its definitions come from.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `apiVersion` | string | yes | User-facing API line identifier; must match Kubernetes API stability convention (`v1`, `v1beta1`, `v1alpha2`) |
| `enabled` | bool or expression | no | Gates this API line. If `false`, no auxiliary or definitions for this line are installed. Defaults to `true`. `context.apiVersion` is available here |
| `placement` | string | no | `"hub"` \| `"runtime"`: the line's default for its auxiliary objects; beats the crate's |
| `system` | object | no | `{vela?, kubernetes?, featureGates?}`, checked only when the line installs. Replaces `minKubeVelaVersion` |
| `source` | object | no | The definition module this line installs: `{name, version, registry?}` in a configured crate registry (OCI or git), `version` exact or a semver range. An `oci` or `git` address is refused. If absent, the line's definitions are the files in `definitions/` |
| `example` | object | no | `{parameter?, facts?}` under which the line installs; read only by `vela def test`, for a line off by default |

### Evaluation order and precedence

```
_imports.cue  →  imported crate _crate.cue  →  _version.cue (per API line)  →  installer's selection
```

1. `_imports.cue` `imports[].enabled` is read; if `false`, the crate is not installed and its files are not fetched
2. The crate's `_crate.cue` `enabled` is evaluated (whether the crate is inline or fetched from a registry); if `false`, every line is off
3. `_version.cue` `enabled` is evaluated per API line; if `false`, that line's auxiliary and definitions are not applied and other lines in the same crate continue
4. The installer's selection (the `type: crate` component's `onlyLines` or `skipLines`, or an addon's `metadata.cue` through [KEP-2.33](../2.33-conditional-addons/README.md)) can switch a line the crate enables off, never one it leaves off on
5. The crate's and each installing line's `system` requirements are checked; an unmet one refuses the install

The crate's Application records every line and whether it installs (`crates.oam.dev/lines`). Recording the gate (`imports`, `crate`, `line` or the installer) and the evaluated expression for each skipped crate or line is planned, with `AddonCrateStatus`.

## Non-Goals

- Introducing a new CRD or controller outside the addon system
- Auto-upgrading addons without operator involvement
- Trait scoping to crate API lines (see FE-2)
- Supporting arbitrary directory names for crate source trees (`crates/` is the required convention; files outside it are not detected)

## Alternatives Considered

### Lock storage: separate `definitionLocks` field vs. normalise into ApplicationRevision

Two approaches to storing the lock are worth comparing when it is implemented (planned, not in 1.12):

**Option A (current design):** Store the resolved canonical triple in a dedicated `ApplicationRevision.spec.definitionLocks` field. The live `Application.spec.components[i].type` is never mutated; it stays as the user wrote it. On subsequent admissions the webhook reads the lock field directly.

**Option B:** Rather than a separate field, the webhook normalises the `type` string to its Form 3 equivalent (`aws-s3/v1/bucket`) and writes the normalised value into the ApplicationRevision's snapshot of the Application spec. The live Application object is not mutated. On subsequent admissions, the webhook compares the incoming type string against the ApplicationRevision's normalised type to decide whether re-resolution is needed.

Option B eliminates the `ComponentDefinitionLock` data structure entirely; the ApplicationRevision snapshot already exists and already records component state. The key question for the implementer is whether webhook-written derived data belongs in `ApplicationRevision.spec.components` alongside the user-authored spec, and whether the comparison logic ("same type as before, now normalised" vs. "user changed the type") is straightforward to implement correctly.

A third variant (mutating the live `Application.spec.components[i].type` in place) creates GitOps drift: Flux and Argo CD would see a perpetual diff between the normalised type on the cluster and the shorthand in Git, re-syncing on every cycle.

**Recommendation for implementers:** Prototype both Option A and Option B and compare on simplicity, operator ergonomics (what does a confused operator see when inspecting an ApplicationRevision?), and edge-case handling (lock staleness, crate uninstall, rollback).

### Group / Crate / Component Directory Layering

**Suggestion:** Introduce a three-level hierarchy within `crates/` (a `group` directory (e.g. `aws`), a `crate` directory beneath it (e.g. `s3`), and component definitions beneath that (e.g. `bucket.cue`)). Under this model, the full path would be `crates/aws/s3/v1/bucket.cue` and the reference syntax would require both a group and crate qualifier.

**Decision: not adopted.** The current two-level structure (`crates/aws-s3/v1/definitions/bucket.cue`) is sufficient and introduces less cognitive overhead for the following reasons:

- **The addon can serve as the grouping structure.** Crates within an addon are naturally grouped by their shared delivery and lifecycle unit (the `Addon` CR itself). `aws-s3` and `aws-rds` are both crates within an `aws` addon, and that addon boundary already conveys the relationship. A formal `group` directory adds a concept without adding capability.
- **Grouping is already expressible via naming convention.** `aws-s3`, `aws-rds`, and `aws-eks` are self-evidently in the same `aws` family. Label selectors (`definition.oam.dev/crate=aws-s3`) already support fleet-level queries by crate. No directory nesting is required to answer "give me all AWS definitions".
- **The reference syntax stays simple.** `type: aws-s3/v1/bucket` maps directly to the concepts users need to know: what definition, at which API line, from which crate. A group layer would require either a path-like `aws/s3/v1/bucket` with a fourth segment or a separate `group` field; both add surface area with no new capability.
- **The four-concept stack is already at the cognitive limit.** Users reason about: addon → crate → API line → definition. Adding `group` as a formal concept between addon and crate increases the stack to five levels. Discovery of "what concrete type do I use?" already requires navigating crate names, API versions, and definition names; a group qualifier makes that traversal harder, not easier.

The naming convention (`{crate}-{apiVersion}-{definition-name}`) already encodes the vendor/service relationship that groups would formalise. If a future use case emerges that naming and label selectors genuinely cannot serve, a group concept can be introduced then with concrete motivation.

## Cross-KEP References

- **KEP-2.13:** Declarative addon lifecycle; Addon CR reconciliation; addon-of-addons composition
- **KEP-2.1:** Definition CRD specs that gain `spec.crate` and `spec.apiVersion` fields

## Open Questions

### OQ-1: How much resolution flexibility is worth the complexity cost?

**Resolved: legacy Form 1 and fully qualified Form 3 only.**

| Form | Syntax | Resolution mechanism | 1.12 |
|------|--------|----------------------|------|
| Legacy (Form 1) | `type: bucket` (no `spec.crate`) | Exact-name GET; non-crate definition only | Built |
| Form 3 | `type: aws-s3/v1/bucket` | Derived name, direct GET, identity checked; no cluster search | Built; the immutability lock is planned |

Form 1 with `spec.crate` present is rejected outright. The old crate-scoped form without a version (`aws-s3/bucket`) was removed early; API versions are always mandatory for versioned references. Form 2 (`v1/bucket`) was carried by earlier drafts and dropped for 1.12: see OQ-2.

**Option A (considered): Make Form 1 legacy-only (drop the crate-resolution branch).**
Removed the global label selector branch of Form 1. Form 1 serves only non-crate-backed definitions via exact-name GET. Adopted.

**Option B (considered): Legacy + fully-qualified only.**
All dynamic resolution is removed. The only supported forms are the legacy exact-name path (non-crate definitions) and Form 3 (fully qualified `{crate}/{apiVersion}/{definition}`, no selector). Adopted for 1.12, with OQ-2.

### OQ-2: Should `v1/bucket` be supported as Form 2?

**Resolved: no.** Earlier drafts adopted it, as a version-scoped reference whose crate is discovered from cluster state at first admission and stored in the lock. 1.12 refuses a two-segment reference instead, as [Design 01](./design/01-crate-crd.md) proposed: without the lock, the crate would be discovered again on every admission, so the same manifest could resolve to a different crate once a second crate shipped the same name at the same line, and a manifest applied to a fresh cluster depends on what else is installed. Form 3 costs the author one more segment and has neither problem. A crate search could return later as a CLI convenience that writes the Form 3 reference, never as something admission resolves.

## Future Enhancements

### FE-1: Version migration workflows

When a component's resolved API version changes (detected as a change in the definition lock, e.g. `resolvedDefinition.apiVersion` moving from `v1` to `v2`, triggered by the author bumping `type: aws-s3/v1/bucket` to `type: aws-s3/v2/bucket`), the crate could supply a prescribed migration workflow that runs with the component's context available. This would allow crate developers to encode migration steps directly into the API line rather than leaving them to operator runbooks.

**Proposed shape.** A `_migrate.cue` file within the crate (location TBD - likely alongside the API line it targets, e.g. `crates/aws-s3/v1-to-v2/_migrate.cue`) would define two things:

- `upgradePermitted: bool`: a CUE expression evaluated against the component context that gates whether the version bump is allowed to proceed at all (e.g. checking that a required field exists in the new spec, or that a precondition on the cluster is met).
- A migration workflow using the existing KubeVela workflow step mechanism, executed when the version change is admitted. The workflow would have access to the component's old and new resolved context.

**Trigger.** The version change is detected at admission by comparing the incoming `type` field against the current definition lock. If the lock held `v1` and the new spec references `v2`, the migration path is entered.

**Open questions for a future KEP:**
- Where exactly does `_migrate.cue` live within the crate directory structure, and how is it discovered?
- How is the workflow stored and executed (as an annotated workflow on the `ComponentDefinition`, a separate CR, or inline in the `_migrate.cue` output)?
- Failure semantics: if the migration workflow fails, does the upgrade roll back, halt pending operator intervention, or proceed regardless?
- Does `upgradePermitted: false` block admission (hard gate) or produce a warning (soft gate)?

### FE-2: Crate-scoped traits and component compatibility

Traits declared within a crate could be scoped to that crate, with compatibility expressed via a `compatibleWith` field on the `TraitDefinition`:

```yaml
compatibleWith:
  - crate: aws-s3
    apiVersions: [v1, v2]
    definitions: [bucket, multipart-bucket]  # omit for "all definitions in this crate"
```

This would allow crate developers to ship traits alongside components and declare exactly which component API lines they apply to. Global/cross-cutting traits (e.g. `scaler`, `gateway`) would remain unscoped and available everywhere.

Key open questions deferred to a future KEP:
- Whether scoping is exclusive (out-of-scope application is a hard rejection) or advisory
- How global traits opt out of scoping
- Whether trait versioning tracks component API lines or is independent
- Is migration only supported between adjacent API lines (`v1` → `v2`) or arbitrary version pairs?