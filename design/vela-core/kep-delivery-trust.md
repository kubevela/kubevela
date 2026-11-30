# KEP: Delivery Trust - Verify What Runs, Contain What Breaks

**Authors**: Anoop Gopalakrishnan

**Status**: Draft

**Created**: 2026-11-29

**Last Updated**: 2026-11-29

**Depends on**: [vNext Roadmap](keps/README.md): [KEP-2.2](keps/2.2-spoke-controller/README.md), [KEP-2.3](keps/2.3-hub-controller/README.md), [KEP-2.5](keps/2.5-credential-model/README.md), [KEP-2.13](keps/2.13-addons/README.md), [KEP-2.20](keps/2.20-crate-versioning/README.md)

**Related**: [Vela MCP](../vela-cli/kep-vela-mcp.md), [defkit](../vela-cli/kep-defkit.md), [Cluster Infrastructure](kep-cluster-infrastructure.md)

> **Status**: Design proposal. API names, fields and flags may change during implementation
> and community review. Nothing here is committed behaviour and nothing has been prototyped.
> Facts about today's code were checked by reading master at `0ab9268` (2026-11-28) and are
> listed under [Verified versus asserted](#verified-versus-asserted).

## Summary

KubeVela decides what runs on every cluster it manages. Today it does not check where an
image came from, whether a definition is the one that was reviewed, or whether a release was
approved for that cluster. If an image later turns out to be bad, KubeVela cannot say where
it is running.

**Why it matters.** KubeVela is the last stop before production for every app on every
cluster it manages, and it holds rights over the whole fleet. Attackers now arrive with valid
credentials and move in hours. A delivery platform that checks nothing passes their work
straight through, to every cluster at once.

This KEP adds a **trust gate** to the delivery path. KubeVela does not sign or scan
anything itself. It checks proof that other systems produce, blocks delivery when proof is
missing, records what it delivered, and helps contain the damage when trust is withdrawn.
It starts with Applications. The same checks are meant to cover cluster planes once the
Cluster Infrastructure KEP lands, because planes are built from definitions too.

| Bet | What it means for the user |
|---|---|
| Nothing changes until you opt in | Upgrading changes no default and no behaviour. Every protection is a switch, and every policy names the clusters and namespaces it covers. Teams move one step at a time and can step back |
| Check proof, do not create it | Signing, scanning and review stay in the tools teams already use. KubeVela ties their proof to one question: may this app, built this way, run on this cluster? |
| Know where it runs, act in minutes | One revocation finds every affected workload across the fleet, stops new rollouts, lists the credentials to rotate, and can run a containment step that people approved in advance |

## Motivation

### Why this matters

Two questions decide whether a team can trust its delivery platform. Can it be tricked into
delivering something bad? Can it be used as the way in? For KubeVela today the answer to
both is yes.

**Today**

```mermaid
flowchart LR
    T1["Bad image<br/>valid signature, stolen CI token"]:::bad
    T2["Definition<br/>edited after review"]:::bad
    T3["Good release"]:::ok
    TV["vela-core<br/>checks none of this"]:::exists
    TP["Production<br/>runs all three"]:::bad
    T1 --> TV
    T2 --> TV
    T3 --> TV
    TV --> TP
    linkStyle 0,1,3 stroke:#DC2626,stroke-width:2px
    classDef exists fill:#DBEAFE,stroke:#2563EB,color:#1E3A8A
    classDef ok fill:#DCFCE7,stroke:#16A34A,color:#14532D
    classDef bad fill:#FEE2E2,stroke:#DC2626,color:#7F1D1D
```

**With this KEP, on a target where the team turned it on**

```mermaid
flowchart LR
    A1["Bad image<br/>valid signature, stolen CI token"]:::bad
    A2["Definition<br/>edited after review"]:::bad
    A3["Good release<br/>reviewed, trusted builder, authorized"]:::ok
    AG{"Trust gate"}:::new
    AH["Not rolled out<br/>last good revision keeps running"]:::bad
    AP["Production<br/>runs only the good release"]:::ok
    A1 --> AG
    A2 --> AG
    A3 --> AG
    AG -- "blocked, with a reason" --> AH
    AG -- "allowed, by digest" --> AP
    linkStyle 0,1,3 stroke:#DC2626,stroke-width:2px
    linkStyle 2,4 stroke:#16A34A,stroke-width:2px
    classDef new fill:#FEF3C7,stroke:#D97706,color:#78350F
    classDef ok fill:#DCFCE7,stroke:#16A34A,color:#14532D
    classDef bad fill:#FEE2E2,stroke:#DC2626,color:#7F1D1D
```

**Colour key for every diagram:** grey is outside KubeVela, blue exists today, amber is new in
this KEP, green is allowed or trusted, red is blocked or bad, purple is the target cluster.

- **A signed image is not an approved release.** A signature says who built an image. It
  does not say the image may run in the payments app on a production cluster. In March 2026
  attackers moved the tags of a popular CI scanner to bad code, stole CI credentials, and
  used them to publish poisoned releases of a widely used package [8]. Those releases came
  from real accounts.
- **Definitions are code that nobody verifies.** A ComponentDefinition is CUE that runs
  inside vela-core with the controller's rights. KubeVela loads it by name. If someone edits
  it, every app that uses it changes.
- **Nobody can answer "where is this running?"** When an image or a library is found to be
  bad, teams search cluster by cluster. KubeVela knows every app and every cluster, but it
  keeps two old revisions and has no index by image.
- **A gate would be easy to walk around.** With default settings an Application author
  borrows the controller's rights. See the code findings below.

### Why now

- **One compromise now reaches thousands.** Researchers counted more than 2,500
  organizations and about 434,000 CI/CD pipelines potentially exposed by the March 2026
  campaign, and the FBI warned that the stolen credentials would be used long after [15].
- **AI is probing open source CI.** In early 2026 an AI-driven bot scanned public
  repositories for weak CI workflows and hit projects at Microsoft, DataDog and the CNCF [9].
  KubeVela is a CNCF project that others install with high rights.
- **The time to react is shrinking.** AI mostly makes old attacks faster [12]. The FBI,
  citing Microsoft, reports intrusions that reached privileged access in under three hours
  [10]. Serious flaws are exploited about three days after disclosure, and one large
  vendor's monthly security fixes grew about ten times between May and October 2026 [11].
  More urgent patches mean more times a team must know exactly where something runs.
- **Agents are joining the delivery path.** Vela MCP lets agents change Applications. Its
  risk rules rate an image tag change as low risk. That is only safe if something checks the
  new image.
- **vNext is being designed now.** Trust between hub and spoke is cheap to design in and
  costly to add later.

### Why KubeVela should do it

```mermaid
flowchart LR
    SCM["Source control<br/>sees one repository"]:::outside
    CI["CI and signer<br/>see one image"]:::outside
    V["KubeVela<br/>sees the app, its definitions,<br/>every image in it<br/>and every cluster it goes to"]:::exists
    K1["Admission on prod-us<br/>sees one Pod"]:::target
    K2["Admission on prod-eu<br/>sees one Pod"]:::target
    K3["Admission on prod-ap<br/>sees one Pod"]:::target
    SCM --> CI --> V
    V --> K1
    V --> K2
    V --> K3
    classDef outside fill:#F3F4F6,stroke:#6B7280,color:#111827
    classDef exists fill:#DBEAFE,stroke:#2563EB,color:#1E3A8A
    classDef target fill:#EDE9FE,stroke:#7C3AED,color:#4C1D95
```

- **Only KubeVela sees the whole release.** Every other tool sees one piece of it.
- **Only KubeVela runs the definitions.** No outside tool can check platform code that
  executes inside vela-core before it executes.
- **Only KubeVela can act per app across a fleet.** It can hold one revision, keep the rest
  deploying, and list the impact for every cluster.
- **KubeVela is itself a target.** Teams choosing a delivery platform ask how it could be
  misused. Today the honest answer includes the findings table below.

### What it costs to do nothing

The same incident, twice:

| Moment | Today | With this KEP, on enforced targets |
|---|---|---|
| A bad release is published with a valid signature | It deploys | Blocked unless source approval, builder and release authorization all line up |
| The advisory comes out | Each team searches its clusters by hand | One revocation returns the impact list for the fleet |
| Stopping the spread | Tell every team and hope nobody redeploys | New rollouts of that digest stop within a minute |
| Cleaning up | Guess which credentials the workload could read | The impact list names them |
| An agent bumps the image tag | Rated low risk and applied | Checked like any other rollout |

### The gap

| Problem | Existing tools | This KEP |
|---|---|---|
| Sign images and record how they were built | Sigstore, SLSA builders | Use |
| Review and approve source | SCM reviews, gittuf, SLSA Source track | Use |
| Scan images and make SBOMs | Trivy, Syft and others | Use |
| Check every Pod at admission | Kyverno, policy-controller | Use, as the independent backstop |
| Tie proof to one app, its definitions and its target cluster | Gap | **Solve** |
| Verify definitions before they run | Gap | **Solve** |
| Find every workload that uses a bad image, across the fleet | Gap (cluster-by-cluster queries) | **Solve** |
| Stop new rollouts and contain, per app, fleet-wide | Gap | **Solve** |

### What we found in vela-core

| With default settings today | Why it matters | Is there a switch today? |
|---|---|---|
| vela-core is bound to `cluster-admin` and impersonation is off | An Application author borrows the controller's rights | Yes: `authentication.enabled` |
| `k8s-objects` and `apply-object` accept any object, and no resource type is denied | An Application could carry the trust policy itself, or KubeVela's own records | Partly: `--allow-resource-types` |
| ResourceTracker, ApplicationRevision and DefinitionRevision have no admission check | Whoever can write them changes what vela-core applies next | No |
| State-keep re-applies stored manifests every 5 minutes without the admission check that dispatch uses | A path that skips the gate, and one that would put back a workload an SRE removed | No |
| Revision hashes are 64-bit and are never checked when a revision is loaded | They cannot prove that content is unchanged | No |
| `ref-objects` can load objects from a URL | Content nobody approved enters the app at render time | Yes: the `DisableReferObjectsFromURL` gate |
| CueX external providers skip TLS verification | Definition logic can be fed by an impersonated endpoint | No. The setting lives in `kubevela/pkg` and vela-core exposes no flag for it |
| The built-in `helmchart` component installs a Helm release while CUE is being rendered, through the Helm SDK | Helm has already applied the chart when `resourceKeeper.Dispatch` sees the same manifests, so a gate placed only there would run too late | No |

The good news: component dispatch and workflow `kube.#Apply` already meet in one function,
`resourceKeeper.Dispatch`, which runs an `AdmissionCheck` handler chain. The gate has a
natural home.

One path gets there too late: the `helmchart` component above. Helm has applied the chart
by the time its manifests reach `Dispatch`. The Helm provider already runs a post-renderer
over every manifest a chart produces, which gives the gate a second place to stand.

### Goals

1. Change nothing for anyone who does not opt in.
2. Offer switches that close the bypass paths above, usable with or without a trust policy.
3. Block a new rollout when the proof a policy requires is missing, wrong, expired or revoked.
4. Run a definition only if its content matches an approved digest.
5. Bind an approval to one app, one cluster and one exact set of inputs, so it cannot be reused.
6. Answer "where is this image running, and what could it reach?" for the whole fleet.
7. Stop new rollouts of a revoked image within a minute, and contain running ones on request.
8. Give developers and agents a clear reason and a next step when a deploy is blocked.

### Non-Goals

1. Changing any default. That would need its own proposal and a deprecation period.
2. Signing, scanning, SBOM generation, code review or CI. KubeVela reads their output.
3. Proving that approved code is safe. A real reviewer can approve bad code, and it will pass.
4. Preventing credential theft or source theft.
5. Replacing Kubernetes admission, RBAC or cloud IAM on the target cluster.
6. Stopping or rolling back running workloads by default.
7. Full visibility into what Helm charts, operators and cloud services create later.
8. Claiming a SLSA level because a provenance file exists.

## Proposal

### Dependencies

This KEP builds on the vNext Roadmap and does not redefine anything vNext owns.

| This KEP needs | From | Used in |
|---|---|---|
| A spoke controller that checks a Component before it renders | KEP-2.2 | Part 4, the spoke-side release check |
| A hub that snapshots definitions and dispatches Component CRs | KEP-2.3 | Part 3 and Part 4 |
| Spoke registration, per-spoke keys and the dispatch HMAC | KEP-2.5 | Part 4. This KEP adds one public key per release authority to what a spoke holds |
| Addons and crates as versioned bundles with a source digest | KEP-2.13, KEP-2.20 | Part 3, signed definition bundles |
| VelaUX plugins and its permission model | `kubevela/velaux` | Part 7 |

One requirement goes back to KEP-2.2: whichever side renders, the spoke must verify the
release authorization itself. The vNext Roadmap lets features land in 1.x ahead of 2.0.
Parts 1, 2 and 5 take that path, because they use today's dispatch code.

### How teams adopt it

**Why opt-in.** KubeVela runs production for people today. A security feature that breaks a
working install gets turned off and is not trusted again.

```mermaid
flowchart BT
    L0["Step 0: Upgrade<br/>You do nothing<br/>Nothing changes"]:::outside
    L1["Step 1: Harden the base<br/>You turn on switches<br/>No path around the gate"]:::new
    L2["Step 2: Audit<br/>You add a TrustPolicy<br/>It reports and never blocks"]:::new
    L3["Step 3: Enforce<br/>You name clusters and namespaces<br/>Only those are gated"]:::ok
    L4["Step 4: Authorize and respond<br/>You add a release authority<br/>Approval per app, fast revocation"]:::ok
    L0 --> L1 --> L2 --> L3 --> L4
    classDef outside fill:#F3F4F6,stroke:#6B7280,color:#111827
    classDef new fill:#FEF3C7,stroke:#D97706,color:#78350F
    classDef ok fill:#DCFCE7,stroke:#16A34A,color:#14532D
```

Read it from the bottom up. Every arrow is a choice the operator makes. KubeVela never takes a step for them.

| You do | What changes |
|---|---|
| Upgrade | Nothing. No default changes. New CRDs install empty. New annotations and status fields are additive |
| Turn on a Part 1 switch | That one protection, on this control plane |
| Create a TrustPolicy (it starts in Audit) | Matched apps get a `Trusted` condition and events. Nothing is blocked |
| Set the policy to Enforce | New rollouts are gated on the clusters and namespaces it names, and nowhere else |
| Create a TrustRevocation | An impact list for the fleet. Blocking happens only on enforced targets |
| Turn any of it off | Back to the earlier behaviour. No data migration |

`vela trust check` (proposed, read-only) shows what each switch would affect before anyone
turns it on:

```text
$ vela trust check
PROTECTION                     STATE   APPS AFFECTED IF TURNED ON
Impersonation                  off     14 have no recorded author
Protect delivery records       off     0
Verify revision digests        off     0
State-keep admission           off     0
No URL ref-objects             off     3   shop/cart, shop/web, ops/dash
CueX TLS verification          off     1   external provider with a self-signed certificate
```

### Words we use

| Word | Meaning here |
|---|---|
| Proof | A signed statement about one exact thing: an image digest, a commit, a release |
| Digest | The SHA-256 of some content. If the content changes, the digest changes |
| Trusted | Passed the checks in the policy that applies. It does not mean safe |
| Release | One app revision going to one cluster: the app spec, its definitions and its image digests |
| Gate | The place in vela-core where a write to a cluster is allowed or blocked |

### Mental model

```mermaid
flowchart TB
    subgraph outside ["Outside KubeVela: others create proof"]
        SRC["Source approval<br/>who reviewed this commit"]:::outside
        BLD["Build provenance<br/>which builder made this image"]:::outside
        REL["Release authorization<br/>this image, this app, this cluster"]:::outside
    end
    SEC["Security team<br/>TrustPolicy, TrustRevocation"]:::new
    subgraph vela ["KubeVela: this KEP checks proof"]
        G1["Check 1: Definitions<br/>match approved digests"]:::new
        G2["Check 2: Images<br/>signed, from a trusted builder"]:::new
        G3["Check 3: Release<br/>authorized for this app and cluster"]:::new
        REC["Delivery record<br/>what went where"]:::new
    end
    subgraph target ["Target cluster: checks again on its own"]
        ADM["Admission policy<br/>checks every Pod"]:::target
        RUN["Running workloads"]:::target
    end
    SRC --> BLD --> REL
    BLD -. proof .-> G2
    REL -. proof .-> G3
    SEC --> G1
    G1 --> G2 --> G3 --> ADM --> RUN
    G3 --> REC
    RUN -. observed digests .-> REC
    linkStyle 2,3 stroke:#16A34A,stroke-width:2px
    classDef outside fill:#F3F4F6,stroke:#6B7280,color:#111827
    classDef new fill:#FEF3C7,stroke:#D97706,color:#78350F
    classDef target fill:#EDE9FE,stroke:#7C3AED,color:#4C1D95
```

Three checks, in order, then a record. The target cluster checks again on its own, so a
bypassed or broken hub is not the last line.

### Principles

1. **Opt-in, always.** No default changes. No check runs unless an operator turned it on or
   a policy matches the target.
2. **A signature alone never allows a deploy.** Policy decides who may sign what, for which
   app and which cluster.
3. **Unknown is not trusted.** Missing proof and a verifier that is down both block new
   rollouts in Enforce mode.
4. **Authors cannot weaken the gate.** Policies belong to the security team. An Application
   cannot pick, edit or skip them.
5. **Check digests, not names.** Tags and definition names can be moved. Digests cannot.
6. **Every write path meets the gate.** Deploy, retry, resume, rollback, delete and state-keep.
7. **Running workloads stay up by default.** The gate blocks new rollouts. Stopping a
   running workload is a separate choice that people make ahead of time.
8. **Do not trust the hub alone.** For the strongest claim, the target cluster checks proof
   that the hub cannot forge.
9. **Say what was not checked.** Status shows coverage gaps instead of hiding them.
10. **Proof is untrusted input.** It is parsed away from cluster credentials and is never
    handed to an agent as instructions.

### Part 1: A hardened base, opt-in

**Why.** A gate that can be walked around gives false comfort, which is worse than no gate.

Every row is off by default. Each can be turned on alone.

| # | Protection | Turn on with | Check first |
|---|---|---|---|
| 1 | Deploy as the author, not as vela-core | Existing `authentication.enabled` and `authentication.withUser` | Authors need RBAC for what their apps create |
| 2 | Applications cannot carry KubeVela's record kinds or the trust kinds | New gate `ProtectDeliveryRecords` | Apps that ship those kinds in `k8s-objects` |
| 3 | Only vela-core adds or changes its records | Same gate | Anyone may still remove an entry, so `vela delete` keeps working. Hand edits used in recovery need a named break-glass identity |
| 4 | SHA-256 digest on both revision kinds, checked on every load | New gate `VerifyRevisionDigest` | Nothing, unless a record was edited |
| 5 | State-keep runs the same admission check as dispatch | New gate `StateKeepAdmission` | Installs that tightened `--allow-resource-types` after resources were dispatched |
| 6 | No `ref-objects` from URLs | Existing gate `DisableReferObjectsFromURL` | Apps that use URL refs |
| 7 | CueX external providers verify TLS | New vela-core flag for the existing `kubevela/pkg` setting | Providers with self-signed certificates |

One Helm value, `security.hardening.enabled` (proposed), turns on rows 2 to 7 together.
Impersonation stays its own step because it needs RBAC work first.

Two things ship for everyone because they change no behaviour:

- **The digest is recorded.** It is stored as an annotation, so existing hashes and revision
  numbers do not change. It is only checked when row 4 is on.
- **KubeVela signs what it ships.** Images are signed today. The Helm chart, built-in
  definitions and catalog addons are added. Nobody is made to verify them.

### Part 2: The trust gate

**Why.** The write to a cluster is the last moment KubeVela can still say no.

**What happens to one rollout**

```mermaid
flowchart TD
    S(["A new revision is ready to roll out"]):::outside
    P{"Does a TrustPolicy match<br/>this cluster and namespace?"}:::new
    M{"Which mode?"}:::new
    C{"Do all checks pass?"}:::new
    AS["Deliver exactly as today"]:::exists
    AU["Deliver exactly as today<br/>and report what would fail"]:::exists
    OK["Deliver by digest<br/>Trusted=True"]:::ok
    NO["Do not roll out<br/>Last good revision keeps running<br/>Trusted=False with a reason"]:::bad
    S --> P
    P -- "no, the default" --> AS
    P -- yes --> M
    M -- Audit --> AU
    M -- Enforce --> C
    C -- yes --> OK
    C -- "no, or cannot check" --> NO
    classDef outside fill:#F3F4F6,stroke:#6B7280,color:#111827
    classDef exists fill:#DBEAFE,stroke:#2563EB,color:#1E3A8A
    classDef new fill:#FEF3C7,stroke:#D97706,color:#78350F
    classDef ok fill:#DCFCE7,stroke:#16A34A,color:#14532D
    classDef bad fill:#FEE2E2,stroke:#DC2626,color:#7F1D1D
```

**Where it sits in the code**

```mermaid
flowchart TB
    APP["Application change"]:::outside --> LOAD["Load definitions"]:::exists
    LOAD --> DG{"Definition check<br/>digest approved?"}:::new
    DG -- yes --> RENDER["Render CUE"]:::exists
    RENDER --> DISP["resourceKeeper.Dispatch<br/>components and workflow steps"]:::exists
    DEL["resourceKeeper.Delete"]:::exists --> AC
    SK["State-keep<br/>every 5 minutes"]:::exists -- "new, Part 1 row 5" --> AC
    DISP --> AC{"AdmissionCheck chain<br/>plus TrustAdmissionHandler"}:::new
    AC -- pass --> API["Target cluster API"]:::target
    DG -- no --> HOLD["Hold at the last good revision"]:::bad
    AC -- fail --> HOLD
    classDef outside fill:#F3F4F6,stroke:#6B7280,color:#111827
    classDef exists fill:#DBEAFE,stroke:#2563EB,color:#1E3A8A
    classDef new fill:#FEF3C7,stroke:#D97706,color:#78350F
    classDef bad fill:#FEE2E2,stroke:#DC2626,color:#7F1D1D
    classDef target fill:#EDE9FE,stroke:#7C3AED,color:#4C1D95
```

- **Two hooks.** One before a definition is evaluated. One before any write to a cluster, as
  a new `TrustAdmissionHandler` in the existing `AdmissionCheck` chain. With no matching
  policy both hooks return at once.
- **One more write path.** The built-in `helmchart` component installs through the Helm SDK
  during rendering, before its manifests reach `Dispatch`. The same check also has to run in that provider's
  post-renderer, which sees every rendered manifest. Images in those charts can then be
  inspected, unlike a Flux `HelmRelease` that is handed to another controller.
- **What the write hook does.** It walks the Pod templates in known workload kinds, resolves
  each tag to a digest once, and checks that digest against the policy. In Enforce mode it
  also rewrites the image reference to the digest, so a tag that moves later changes nothing.
- **What it cannot see.** Helm releases and operator resources hide their images. These are
  reported as `CoverageIncomplete`. In Enforce mode they are denied unless the policy lists
  the kind. The target cluster's own admission policy is the backstop, because it sees the
  real Pods.
- **When the gate says no.** The app stays on its last good revision and keeps running, the
  same way a failed mandatory global policy holds an app today (an alpha feature). Nothing is
  torn down.

**One policy resource.** Cluster-scoped and owned by the security team:

```yaml
apiVersion: security.oam.dev/v1alpha1   # proposed
kind: TrustPolicy
metadata:
  name: production
spec:
  mode: Enforce                 # Off | Audit | Enforce. A new policy defaults to Audit
  appliesTo:
    clusters: [prod-us, prod-eu]
    namespaceSelector:
      matchLabels: {security.oam.dev/tier: production}
  images:
    signedBy:
      - issuer: https://token.actions.githubusercontent.com
        identity: https://github.com/acme/builds/.github/workflows/release.yml@refs/heads/main
    builtBy: [https://github.com/acme/builds/.github/workflows/release.yml]
  definitions:
    publishedBy: [platform-team@acme.example]
  release:
    authorizedBy: release-authority     # Phase 2
  uninspectedKinds:
    allow: []                   # kinds whose images KubeVela cannot see; empty means deny
  onRevocation: BlockNew        # Alert | BlockNew | Contain
```

If more than one policy matches a target, all of them must pass. On an enforced target a
pinned definition must stay pinned, so `app.oam.dev/autoUpdate` is rejected there.

**Enforce needs the hardened base.** KubeVela refuses to switch a policy to Enforce until
Part 1 rows 1 to 6 are on. It never turns them on by itself. If one is turned off later, the
policy shows `EnforcementReady=False`. Audit works on any install.

**Status.** A matched Application gets a `Trusted` condition. Apps that no policy matches
get nothing new.

```mermaid
stateDiagram-v2
    [*] --> NotChecked: no policy matches
    NotChecked --> Unknown: a policy now matches
    Unknown --> Trusted: all checks pass
    Unknown --> Blocked: a check fails
    Blocked --> Trusted: fixed, or new proof
    Trusted --> Revoked: revocation matches
    Revoked --> Contained: action is Contain
    Revoked --> Trusted: patched release
    Contained --> Trusted: patched release
    classDef plain fill:#F3F4F6,stroke:#6B7280,color:#111827
    classDef wait fill:#FEF3C7,stroke:#D97706,color:#78350F
    classDef ok fill:#DCFCE7,stroke:#16A34A,color:#14532D
    classDef bad fill:#FEE2E2,stroke:#DC2626,color:#7F1D1D
    class NotChecked plain
    class Unknown wait
    class Trusted ok
    class Blocked,Revoked,Contained bad
```

`Trusted` is True in the green state, Unknown in the amber one, and False in the red ones.
Unknown is never treated as trusted. It also covers a verifier that is down.

| Reason | What the developer is told |
|---|---|
| `ImageUnsigned` | This image has no signature from a signer the policy trusts |
| `BuilderNotTrusted` | This image was not built by an approved builder |
| `DefinitionNotApproved` | This definition's content does not match an approved digest |
| `ReleaseNotAuthorized` | No valid authorization for this app on this cluster |
| `Revoked` | Security has revoked this image, builder or definition |
| `VerifierUnavailable` | The check could not run. New rollouts wait. Running workloads are untouched |
| `CoverageIncomplete` | Part of this app could not be inspected |

**The verifier is a separate process.** It fetches and parses proof, and has no write access
to any cluster. vela-core asks it for a verdict and caches the answer by image digest, policy
digest and revocation number. The first verifier uses Sigstore. It is only installed when a
policy exists.

### Part 3: Definitions are code

**Why.** A definition runs inside vela-core with more rights than any image it deploys, and
one edit reaches every app that uses it.

- **Scope.** Everything CueX evaluates inside vela-core: Component, Trait, Policy,
  WorkflowStep and Source definitions, `spec.extends` parents, global policies, and the
  definitions inside addons and crates.
- **Approval by digest.** Definitions arrive in a signed bundle. KEP-2.13 proposes a
  `resolvedSourceDigest` for each addon source, which this KEP builds on. vela-core records
  which bundle each DefinitionRevision came from and checks it before evaluation.
- **Hand-applied definitions.** `vela def apply` carries no proof. On an enforced target the
  definition runs only if the policy lists its digest. Elsewhere it runs as today.
- **Image parameters.** A definition may mark which parameters are images, with a `+image`
  comment marker in CUE and an `.Image()` helper in defkit. This lets the hub know the images
  before anything is rendered. Definitions without the marker keep working.

### Part 4: Release authorization

**Why.** Most real attacks use a valid artifact in the wrong place. An approval that is not
tied to one app and one cluster can be replayed somewhere else.

Phase 2 adds an approval that names the app,
the cluster and the exact inputs. A policy asks for it with `release.authorizedBy`. Policies
that leave it out do not need it.

```yaml
# Signed by the release authority. Format: in-toto statement. Type name is proposed.
predicateType: https://kubevela.io/attestations/release/v1alpha1
predicate:
  application: {namespace: payments, name: payments, uid: 7c1e0d52}
  cluster: prod-us
  inputs: sha256:<digest of app spec, definition digests, image digests, policy digest>
  notAfter: "2026-12-01T00:00:00Z"
```

`vela trust plan payments --cluster prod-us` prints the inputs digest for the authority to
sign. The authority can be a person, an automated policy, or both. KubeVela checks only the
signature, the binding and the expiry.

**Why inputs and not rendered output.** KEP-2.2 has not decided whether the hub or the spoke
renders. Inputs are known on the hub either way, so this design works with both answers.

```mermaid
flowchart TB
    RA["Release authority<br/>signs with its own key"]:::outside
    BAD["Compromised hub<br/>forged Component, valid HMAC"]:::bad
    subgraph hub ["Hub"]
        H1["Resolve and snapshot<br/>definitions"]:::exists
        H2["Attach the release<br/>authorization"]:::new
        H3["Dispatch Component<br/>HMAC from KEP-2.5"]:::exists
    end
    subgraph spoke ["Spoke"]
        S1{"HMAC valid?<br/>it came from my hub"}:::exists
        S2{"Authorization valid?<br/>checked with the<br/>authority's public key"}:::new
        S3["Render, check images,<br/>apply"]:::ok
        SX["Refuse and report"]:::bad
    end
    RA --> H2
    H1 --> H2 --> H3 --> S1
    BAD --> S1
    S1 -- yes --> S2
    S1 -- no --> SX
    S2 -- yes --> S3
    S2 -- "no: the hub cannot forge this" --> SX
    linkStyle 4,6,8 stroke:#DC2626,stroke-width:2px
    linkStyle 7 stroke:#16A34A,stroke-width:2px
    classDef outside fill:#F3F4F6,stroke:#6B7280,color:#111827
    classDef exists fill:#DBEAFE,stroke:#2563EB,color:#1E3A8A
    classDef new fill:#FEF3C7,stroke:#D97706,color:#78350F
    classDef ok fill:#DCFCE7,stroke:#16A34A,color:#14532D
    classDef bad fill:#FEE2E2,stroke:#DC2626,color:#7F1D1D
```

The KEP-2.5 HMAC proves a Component came from the hub. It cannot prove the hub was right,
because the hub makes it. The release authorization is signed by a party the hub cannot
impersonate, and the spoke checks it with a public key. A forged Component passes the first
check and fails the second. In 1.x the same role is played by an admission policy on the
target cluster.

### Part 5: Lineage, revocation and containment

**Why.** Prevention sometimes fails. What limits the damage then is how fast a team can find
and stop, and three hours is not long.

**Delivery record.** On every successful dispatch to a target that a policy matches,
vela-core writes a small record: app revision, cluster, image digests, definition digests,
policy digest, time. Records go to an append-only store outside the cluster, because
ApplicationRevisions are garbage-collected and ResourceTrackers disappear with the app.
Observed Pod digests are read back through the existing multi-cluster query path and stored
beside what was dispatched. The two are labelled differently: dispatched is not the same as
running.

```mermaid
sequenceDiagram
    autonumber
    actor Sec as Security
    participant V as vela-core
    participant T as Target clusters
    actor SRE
    rect rgba(37, 99, 235, 0.14)
    Note over Sec,V: Find
    Sec->>V: TrustRevocation for image digest X
    V->>V: Find every workload using X
    V-->>Sec: Impact list, credentials to rotate
    end
    rect rgba(220, 38, 38, 0.14)
    Note over V,T: Stop
    V->>T: Stop new rollouts of X on enforced targets
    Note over T: Running Pods keep running unless Contain is set
    end
    rect rgba(22, 163, 74, 0.14)
    Note over V,SRE: Recover
    SRE->>V: Roll forward to a patched digest
    V->>T: Dispatch patched release
    Sec->>V: Close the revocation
    end
```

```yaml
apiVersion: security.oam.dev/v1alpha1   # proposed
kind: TrustRevocation
metadata:
  name: litellm-2026-03
spec:
  reason: Compromised package in image
  match:                        # at least one is required
    images: ["sha256:<digest>"]
    builders: []
    definitions: []
    packages: ["pkg:pypi/litellm@1.82.7"]   # matched against stored SBOMs
  action: BlockNew
```

| Action | New rollouts on enforced targets | Running workloads | State-keep |
|---|---|---|---|
| `Alert` | Allowed | Untouched | Normal |
| `BlockNew` (default) | Blocked | Keep running | Fixes drift, but will not create a missing object that uses a revoked image |
| `Contain` | Blocked | A containment step that was approved in advance runs | Keeps the contained state in place |

On targets with no enforcing policy a revocation reports and blocks nothing.

- **Containment steps** are workflow steps named in the TrustPolicy, such as a deny-all
  NetworkPolicy or scale to zero. Because the security team approved them ahead of time for
  named targets, they run without waiting for a person. Everything else needs a human
  through the existing workflow suspend.
- **Credentials to rotate.** Removing a bad image does not un-steal what it read. The impact
  list names the ServiceAccount, mounted Secrets and cloud role of each affected workload.
- **Emergency patches.** A patched image built by a trusted builder passes the gate with no
  extra human step, if the release authority's policy auto-approves digest-only changes. The
  gate reports its own latency so a slow verifier is seen before an incident.
- **Break-glass.** A time-boxed exception inside the TrustPolicy, written by the security
  team, audited, and visible in status. It never applies fleet-wide.

### Part 6: Agents and Vela MCP

**Why.** Agents raise the number of changes. The checks must not depend on a person reading
each one.

- **The agent is the user.** Vela MCP already works this way. The same TrustPolicy applies,
  and Part 1 stops an agent from changing a policy through an Application.
- **Preflight.** Where a policy matches, `diff_application` adds a trust verdict per image,
  so an agent sees a block before it applies.
- **Risk class.** Where a policy matches, an image change is LOW only if the new digest
  passes preflight, and HIGH if it does not. Where no policy matches, the risk rules stay as
  they are today.
- **Proof is data.** MCP returns verdicts and reason codes. Free text from attestations,
  SBOMs and advisories is not passed to the agent.
- **Agents cannot approve.** Release authorizations are signed outside KubeVela.

### Part 7: The VelaUX experience

**Why.** A block that people do not understand gets switched off. Each person should see why
something was stopped and what their own permissions let them do about it.

VelaUX shows what a person's permissions allow, not what their job title is. One person may
hold several of the rows below.

```mermaid
flowchart TB
    subgraph apps ["Application pages"]
        A1["Status page<br/>adds a trust badge per target"]:::exists
        A2["Deploy dialog<br/>adds a preflight result"]:::exists
        A3["Trust tab<br/>images, signer, builder,<br/>reason and next step"]:::new
    end
    subgraph platform ["Platform pages"]
        D1["Definitions<br/>adds digest, publisher, used-by"]:::exists
        C1["Clusters<br/>adds policies, mode, coverage"]:::exists
        T1["Trust policies<br/>readiness, Audit to Enforce"]:::new
        T2["Revocations<br/>impact, progress,<br/>credentials to rotate"]:::new
    end
    A1 --> A3
    A2 --> A3
    A3 -- "which policy matched" --> T1
    D1 -- "which policy needs it" --> T1
    C1 --> T1
    T1 -- "what is affected" --> T2
    classDef exists fill:#DBEAFE,stroke:#2563EB,color:#1E3A8A
    classDef new fill:#FEF3C7,stroke:#D97706,color:#78350F
```

| If your permissions let you | You see | You can do |
|---|---|---|
| View an application | A trust badge per target. The Trust tab: each image digest, who signed it, which builder made it, the release approval, the policy that matched, and the reason and next step if it is blocked | Nothing new |
| Deploy an application | A preflight result in the deploy dialog: pass or fail per target, before anything is applied | Deploy. On an enforced target a failed check cannot be skipped |
| View definitions | Each definition's digest, bundle and publisher, whether it is approved, and which apps use it | Nothing new |
| Manage definitions | Before publishing: which apps on enforced targets will wait for a new approval | Publish. Approval stays with the policy |
| View clusters and targets | Which policies match each cluster, their mode, coverage, and the state of the Part 1 switches | Nothing new |
| View trust policies (new) | Every policy, where it applies, its trusted signers and builders, and how many apps would pass Enforce today | Nothing new |
| Manage trust policies (new) | The same, plus what is missing before Enforce is possible | Create a policy, which starts in Audit. Edit it. Move it to Enforce. Add a time-boxed exception |
| View revocations (new) | Open revocations, the impact list, progress per cluster, and the credentials to rotate | Nothing new |
| Manage revocations (new) | A preview of the impact before confirming | Create a revocation, choose its action, close it |

The Trust tab for one app, as a sketch:

```text
payments > Trust                                       Policy: production (Enforce)

TARGET    STATE     IMAGE                    SIGNED BY          BUILT BY           RELEASE
prod-us   Trusted   payments@sha256:9f2c..   acme release.yml   acme release.yml   approved until 1 Dec
prod-eu   Blocked   payments@sha256:41ab..   acme release.yml   unknown builder    none

  prod-eu  BuilderNotTrusted
  This image was not built by an approved builder.
  Next step: rebuild with the release workflow. Policy owners: holders of "Manage trust policies".
```

- **No new power.** Every screen calls the same API as the CLI with the caller's identity.
  Hiding a button is never the control.
- **Opt-in here too.** The pages ship as a VelaUX plugin. With no plugin and no policy,
  VelaUX looks as it does today.
- **Every block has a next step.** Each reason maps to one plain sentence and one action the
  viewer may take, or the name of the permission that can.
- **Same data in the CLI.** `vela trust status`, `check`, `plan` and `impact`.

The two new permissions follow VelaUX's existing model of a resource plus actions:
`trustPolicy` and `trustRevocation`, each with view and manage.

### What must be true outside KubeVela

| Proof | Who creates it | What KubeVela expects |
|---|---|---|
| Source approval | SCM review rules, or an independent tool such as gittuf [7] | The commit named in build provenance was reviewed by someone other than its author |
| Build provenance | The build platform, not the build job [4][5] | A trusted builder identity. The SLSA level comes from who the builder is, not from a field in the file |
| Release authorization | A release authority | The statement in Part 4 |
| Reviewer approval | A person | Signing should need the person present, for example a hardware key touch. Malware and agents on a laptop can otherwise sign for them |

## Examples

### A normal deploy

```mermaid
sequenceDiagram
    autonumber
    actor Dev
    participant CI
    participant RA as Release authority
    participant V as vela-core
    participant T as prod-us
    rect rgba(107, 114, 128, 0.14)
    Note over Dev,RA: Outside KubeVela, proof is created
    Dev->>CI: Merge reviewed change
    CI->>CI: Build, sign, write provenance
    CI->>RA: Request release
    RA-->>CI: Signed authorization
    end
    rect rgba(217, 119, 6, 0.14)
    Note over Dev,V: KubeVela checks proof
    Dev->>V: Apply Application
    V->>V: Check definitions, image, authorization
    end
    rect rgba(124, 58, 237, 0.14)
    Note over V,T: Target cluster checks again
    V->>T: Dispatch by digest
    T->>T: Admission policy checks the Pod
    V-->>Dev: Trusted=True
    end
```

The developer writes an ordinary Application. No keys, no trust fields.

### What happens when things go wrong

All rows assume an enforced target. On any other target the outcome is the same as today.

| Situation | Result | Stopped by |
|---|---|---|
| Stolen CI token builds from an unreviewed commit | Blocked: `ReleaseNotAuthorized` | Source approval and release authority |
| Attacker changes the build workflow | Blocked: `BuilderNotTrusted` | Trusted builder list |
| Tag is moved after approval | No effect. KubeVela applies the approved digest | Digest pinning |
| Someone edits a shared definition | Blocked before it runs: `DefinitionNotApproved` | Definition check |
| A valid image is added to a different app | Blocked: `ReleaseNotAuthorized` | Binding to app and cluster |
| A deployed image is found to be bad | New rollouts stop. Impact list in minutes | Revocation and lineage |
| The hub is compromised | The target refuses what was not authorized | Spoke check or target admission |
| A real reviewer approves bad code | **Passes.** Outside what this KEP can detect | Nothing here |

## Alternatives considered

| Alternative | Why not |
|---|---|
| Turn the protections on by default | It breaks working installs: URL refs in use, authors without RBAC, hand edits to records during recovery. Defaults are a later and separate decision |
| Leave it all to Kyverno on each cluster | It checks one Pod at a time. It cannot bind proof to an app, verify definitions, hold a revision, or answer fleet-wide questions. It stays as the backstop |
| A trust check written as a workflow step or a policy in the Application | The author can remove it |
| Four CRDs as in the first draft (profile, binding, release, revocation) | Profile and binding merge into `TrustPolicy`. A protected ApplicationRevision plus the delivery record replaces the release CRD |
| Authorize the rendered output instead of the inputs | Depends on an open vNext decision and puts rendered Secret material into the signed scope |
| Verify inside the vela-core process | Parsing untrusted proof next to the controller's credentials adds attack surface |
| Allow Enforce without the hardened base | The gate could be bypassed and the word "enforce" would be false. Audit covers that case honestly |

## Risks

| Risk | Mitigation |
|---|---|
| Opt-in leaves many installs unprotected | `vela trust check` shows the gap in one command. The chart notes already recommend impersonation. Docs follow the five steps |
| A switch breaks a recovery habit, such as editing a ResourceTracker by hand | Off by default. The check command lists what is affected first. A named break-glass identity is allowed. Turning the switch off restores the old behaviour |
| The gate slows every reconcile | With no matching policy the hooks return at once. Verdict cache. Proposed targets, not yet measured: under 2 seconds warm and under 10 seconds cold for a ten-image app |
| Verifier or registry outage blocks an urgent patch | Running workloads are untouched. Cached verdicts with a bounded lifetime. Break-glass for named targets |
| Teams stay in Audit forever | Readiness report per policy: how many apps would pass Enforce today |
| Coverage gaps read as safety | `CoverageIncomplete` is a visible reason. Enforce denies uninspected kinds by default |
| Render-time reads change the output after approval | Policy limits which SourceDefinitions and providers an enforced app may use |
| The verifier becomes the new target | No cluster write access. Target admission does not depend on it |
| Approvals turn into rubber stamps under AI-speed change volume | Outside KubeVela's control. The KEP states it and asks for user-present signing |

## Milestones

| Phase | Scope | Depends on | Exit criteria |
|---|---|---|---|
| P0, hardened base | Part 1 switches, all off by default. `vela trust check`. Signed chart, definitions and addons | Nothing | With every switch off, the existing e2e and upgrade suites pass with no behaviour change. With the switches on, an Application cannot write a record kind or a trust kind, an edited ResourceTracker is rejected, and state-keep passes `AdmissionCheck` |
| P1, verify | `TrustPolicy`, verifier, both hooks, Audit and Enforce, built-in workload kinds, `Trusted` condition. VelaUX: badge, Trust tab, preflight | P0 | With no policy, no check runs. On an enforced target an unsigned image, a wrong builder, a moved tag and an edited definition are each blocked with the right reason. A developer who removes a workflow step or picks another policy changes nothing |
| P2, authorize | Release authorization, `vela trust plan`, spoke-side check | KEP-2.2, KEP-2.3, KEP-2.5 | An approval replayed on another app, namespace or cluster is refused. A hub with a stolen HMAC key cannot get an unapproved release onto a spoke |
| P3, respond | Delivery record, `TrustRevocation`, impact list, containment steps. VelaUX: policy and revocation pages | P1 | A revocation stops new rollouts on connected, enforced clusters within 60 seconds. Impact for 10,000 app revisions returns within 30 seconds. Unrelated apps keep deploying |
| P4, agents and ecosystem | MCP preflight and risk rule, defkit `.Image()`, signed crate bundles, more verifiers | Vela MCP, defkit, KEP-2.13, KEP-2.20 | An agent is told why a deploy is blocked before it applies. MCP behaviour is unchanged where no policy matches |

Each phase is useful alone. P0, P1 and P3 use the 1.x dispatch path and can land ahead of 2.0.
The API and CLI come first in every phase. VelaUX pages follow and never block a phase.

## Verified versus asserted

**Verified by reading code** at `kubevela/kubevela` master `0ab9268`:

| Fact | Where |
|---|---|
| Impersonation off by default, and `cluster-admin` bound in that case | `charts/vela-core/values.yaml`, `templates/kubevela-controller.yaml` |
| Any object accepted by `k8s-objects` and `apply-object` | `vela-templates/definitions/internal/` |
| No resource type denied by default; `AdmissionCheck` called from dispatch and delete only | `pkg/resourcekeeper/admission.go`, `dispatch.go`, `delete.go`, `statekeep.go` |
| Workflow `kube.#Apply` goes through `Dispatch` | `pkg/controller/core.oam.dev/v1beta1/application/generator.go` |
| No admission rule for the three record kinds | `charts/vela-core/templates/admission-webhooks/` |
| `vela delete` in interactive mode updates ResourceTrackers as the user | `references/cli/delete.go` |
| 64-bit revision hash; pinned revisions loaded by name; `autoUpdate` float | `pkg/controller/utils/utils.go`, `pkg/oam/util/helper.go` |
| Pinned apps are rebuilt from the stored ApplicationRevision | `pkg/appfile/parser.go` |
| Revision limits of 2 and a 5 minute resync | `charts/vela-core/values.yaml` |
| URL `ref-objects` allowed by default, with an existing gate to turn them off | `pkg/features/controller_features.go` |
| CueX external provider TLS check off by default; vela-core registers no flag for it | `kubevela/pkg` main `cue/cuex/runtime/provider.go`; `cmd/core/app/config/cue.go` |
| Image tag change rated LOW | `pkg/mcp/risk.go` |
| Images signed, SBOM attested, SLSA provenance generated on release | `.github/workflows/registry.yml`, `release.yml` |
| No Sigstore, in-toto or SLSA verification code | search of `pkg`, `cmd`, `apis`, `references` |
| A failed mandatory global policy holds an app at its revision | `policy_hold.go` |
| `helmchart` renders with `helm.#Render`, which installs or upgrades a release through the Helm SDK with a post-renderer, and returns the manifests that are dispatched afterwards | `vela-templates/definitions/internal/component/helmchart.cue`, `pkg/cue/cuex/providers/helm/install.go`, `upgrade.go`, `postrender.go`, `pkg/cue/cuex/compiler.go` |
| ResourceTracker writes during dispatch keep the Application author's identity in the request context | `pkg/resourcekeeper/dispatch.go`, `utils.go`, `pkg/auth/round_trippers.go` |
| VelaUX permissions are a resource path plus actions, and VelaUX loads plugins | `kubevela/velaux` at `6fed0ed`: `pkg/server/domain/service/rbac.go`, `plugins/` |

**Asserted, not verified.** Every API, command, gate, condition and reason in this document
is proposed. Performance numbers are targets. vNext behaviour is taken from draft KEPs. No
prototype, benchmark or penetration test exists.

## Unresolved questions

1. One `TrustPolicy`, or separate profile and binding so platform teams can own the binding?
2. Built-in Sigstore verifier, or delegate all verification to an engine such as Kyverno?
3. Admission for record kinds: the existing webhook server, or ValidatingAdmissionPolicy with a minimum Kubernetes version?
4. Which store holds delivery records: an OCI registry, object storage, or a pluggable interface only?
5. Names of the new gates, the Helm value, the image marker and the API group.
6. Which containment steps are safe to approve in advance, and who signs off on that list?
7. Where does the spoke get the release authority's public key, and how is it rotated? To settle with KEP-2.5.
8. Should a `TrustRevocation` carry a signed advisory that spokes verify, or is RBAC on the hub enough for the first release?
9. Should a revocation be able to block on a target that has no enforcing policy, if security asks for it by name?
10. Do the trust pages ship as a VelaUX plugin, as proposed, or inside VelaUX itself?
11. With impersonation on, ResourceTracker writes appear to go out under the Application author's identity. How does Part 1 row 3 tell vela-core's own writes from an author's? One option is to write records as vela-core itself. This was read in code and not tested on a cluster.
12. How does the verifier reach private registries to resolve tags and fetch signatures? The pull secrets live on the target clusters, not next to the verifier.
13. A revocation by package needs SBOMs. Where do they come from, and where are they kept: fetched from image attestations on demand, or indexed when a delivery record is written?

## References

1. KubeVela Application Version Control: https://kubevela.io/docs/end-user/version-control/
2. KubeVela Definition Version Control: https://kubevela.io/docs/platform-engineers/x-def-version/
3. SLSA v1.2 Source requirements: https://slsa.dev/spec/v1.2/source-requirements
4. SLSA v1.2 Build provenance: https://slsa.dev/spec/v1.2/build-provenance
5. SLSA v1.2 Verifying artifacts: https://slsa.dev/spec/v1.2/verifying-artifacts
6. in-toto Attestation Framework: https://github.com/in-toto/attestation
7. gittuf, OpenSSF incubating project: https://openssf.org/blog/2025/06/06/from-sandbox-to-incubating-gittufs-next-step-in-open-source-security/
8. SANS, the TeamPCP supply chain campaign: https://www.sans.org/blog/when-security-scanner-became-weapon-inside-teampcp-supply-chain-campaign
9. StepSecurity, hackerbot-claw and GitHub Actions: https://www.stepsecurity.io/blog/hackerbot-claw-github-actions-exploitation
10. OODA Loop on FBI FLASH-20261113-001 (ARTEX): https://oodaloop.com/analysis/ooda-original/fbi-flash-on-artex-agentic-ai-hacking-frameworks-move-from-pen-testing-tool-to-mainstream-threat/
11. CYFIRMA, supply chain risk and AI-enabled attacks: https://www.cyfirma.com/research/threat-horizon-after-black-october-where-supply-chain-risk-and-ai-enabled-attacks-are-heading/
12. Recorded Future, AI cyber threat trends 2026: https://www.recordedfuture.com/research/ai-cyber-threat-trends-2026
13. Sigstore: https://docs.sigstore.dev/
14. Kyverno ImageValidatingPolicy: https://kyverno.io/docs/policy-types/image-validating-policy/
15. CloudSEK, reach of the March 2026 supply chain campaign: https://www.cloudsek.com/blog/ai-supply-chain-breach-2500-companies-434000-cicd-pipelines
- KEP: vNext Roadmap and sub-KEPs 2.2, 2.3, 2.5, 2.13, 2.16, 2.20, `design/vela-core/keps/`
- KEP: Vela MCP, `design/vela-cli/kep-vela-mcp.md`
- KEP: Definition Kit (defkit), `design/vela-cli/kep-defkit.md`
- KEP: Cluster Infrastructure Abstraction, `design/vela-core/kep-cluster-infrastructure.md`
