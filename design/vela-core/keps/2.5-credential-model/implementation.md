# KEP-2.5 implementation: dispatch integrity

The build reference for KEP-2.5's dispatch sections, from "Dispatch Integrity: Hub Signing" to "Revocation", as built on
`feat/component-dispatch`. The [README](README.md) stays the design; this file is what the code does, so the same thing can
be rebuilt from upstream master. Where the two disagree, see [Differences from the design](#differences-from-the-design).

Component dispatch is a concept with a working prototype. Nothing here is release-planned.

## Status

| Part | Status |
| --- | --- |
| Bootstrap, spoke registration, token rotation protocol, secret lifecycle, bootstrap credential refresh, ECDH / AES-GCM / RSA-OAEP primitives | Not part of this build |
| Hub signing of every Component (Ed25519, canonical JSON) and vela-agent verification | Built |
| Producer admission webhook for Components | Built |
| Signing keys Secret, key IDs, first key on first use | Built |
| Sealing keys (X25519 derived by HKDF, NaCl anonymous box) | Built |
| Trust push to every joined cluster, reverting foreign keys | Built (event only, no cluster condition) |
| Trust under pull delivery | Proposed |
| Rotation on request and on a schedule, re-sign at the same revision, retirement | Built |
| Revocation | Built |
| `SigningKeysPilingUp`, removed-keys bookkeeping, metrics | Built |
| R1: trust root pinned at join | Built |
| R2: root-signed, versioned trust lists, accepted list on the spoke | Built |
| R3: narrow dispatch credential (`vela cluster join --dispatch-only`) | Built; reads every Secret on the spoke (open) |
| R4: vela-agent signs each status, hub verifies on dispatch-only clusters | Built |
| Pinning a root on a cluster joined earlier without a re-join | Proposed |
| Dispatch token rotation | Proposed |

## Files

Build them in this order; each row only needs the rows above it.

| # | File | What it is for |
| --- | --- | --- |
| 1 | `pkg/componentdispatch/sign.go` | `Signer`, `TrustedKeys.Verify`, `SameSpec`, canonical JSON, the signing message |
| 2 | `pkg/componentdispatch/keys.go` | Signing keys Secret: `EnsureSigningKeys`, rotate, revoke, retire, removed keys, `TrustSecretData`, `TrustedKeysFromSecret`, `HubKeys`, `ReadThrough` |
| 3 | `pkg/componentdispatch/seal.go` | Sealing keys derived from each signing seed, `Seal` / `Open`, `SealingKeysFromSecret`, `TrustEntryKeyID` |
| 4 | `pkg/componentdispatch/trustroot.go` | Trust-root key, `PinRoot`, `ReadPinnedRoot`, `SignTrustList`, `VerifyTrustList` |
| 5 | `pkg/componentdispatch/status_sign.go` | vela-agent's status key, `SignStatus`, `VerifyStatus`, `FormatAgentKey` / `ParseAgentKey`, `LazyAgentKey` |
| 6 | `pkg/monitor/metrics/component_dispatch.go` | The two signing key gauges |
| 7 | `pkg/controller/core.oam.dev/v1alpha1/component/trust.go` | `SecretKeySource` (vela-agent's view of trust, accepting root-signed lists) and `TrustPusher` (the hub's push loop) |
| 8 | `pkg/controller/core.oam.dev/v1alpha1/component/status.go` | `writeStatus` signs every status vela-agent writes |
| 9 | `pkg/controller/core.oam.dev/v1alpha1/component/component_controller.go` | `verify` maps signature errors to condition reasons; a watch on the trust Secret re-checks unverified Components |
| 10 | `pkg/webhook/core.oam.dev/v1alpha1/component/validating_handler.go` | Producer admission |
| 11 | `cmd/core/app/config/agent.go`, `cmd/core/app/component_dispatch.go`, `cmd/core/app/server.go` | Flags, wiring of vela-agent, the webhook and the trust push |
| 12 | `charts/vela-core/values.yaml`, `templates/kubevela-controller.yaml`, `templates/admission-webhooks/validatingWebhookConfiguration.yaml`, `hack/debug-webhook-setup.sh` | Chart values, controller args, the webhook, the debug webhook path |
| 13 | `pkg/controller/core.oam.dev/v1beta1/application/component_key_watch.go` | Reconcile every dispatched Application when the active key changes or a key leaves |
| 14 | `pkg/controller/core.oam.dev/v1beta1/application/component_dispatch_handler.go`, `component_delivery.go` | Sign on delivery, `resignComponents`, `trustStatus` / `agentStatusKey` |
| 15 | `pkg/multicluster/dispatch_credential.go` | `ProvisionDispatchCredential`, `PinTrustRoot`, the dispatch-only join steps |
| 16 | `pkg/multicluster/cluster_management.go` | `JoinClusterDispatchOnlyOption`, label and annotation on the hub's cluster Secret |
| 17 | `references/cli/cluster.go` | `vela cluster join --dispatch-only` |

## API

The signature fields on `Component` (`apis/core.oam.dev/v1alpha1/component_object_types.go`, trimmed):

```go
type ComponentSpec struct {
	Target ComponentTarget `json:"target"`
	// +kubebuilder:validation:Minimum=1
	Revision int64 `json:"revision"`
	Delete bool `json:"delete,omitempty"`
	Resources []ComponentResource `json:"resources,omitempty"`
	Apply ComponentApply `json:"apply,omitempty"`
	Health ComponentHealth `json:"health,omitempty"`
	PostRender *ComponentPostRender `json:"postRender,omitempty"`
	Observe []ComponentObservation `json:"observe,omitempty"`
	Payload *ComponentPayload `json:"payload,omitempty"` // secretRef, format, sha256
	Requester *ComponentRequester `json:"requester,omitempty"`
	// Signature is the hub's signature over the rest of the spec.
	Signature ComponentSignature `json:"signature"`
}

type ComponentSignature struct {
	KeyID string `json:"keyID"`
	Value string `json:"value"` // base64 (standard) of the raw Ed25519 signature
}

type ComponentStatus struct {
	// ... observedGeneration, observedRevision, conditions, health, observed, resources
	// SealedObserved holds the sensitive ones: by resource role, then name, the value's JSON
	// sealed to the sealing key of SealedWith.
	SealedObserved map[string]map[string]string `json:"sealedObserved,omitempty"`
	// SealedWith is the hub key ID whose sealing key the sealed values are sealed to: the key
	// that signed the spec they were observed for.
	SealedWith string `json:"sealedWith,omitempty"`
	// Signature is vela-agent's signature over the rest of the status and the Component's UID.
	Signature *ComponentSignature `json:"signature,omitempty"`
}
```

`spec.signature` is required by the schema but carries no validation markers; the hub always sets it, and vela-agent refuses an
empty one (`Unsigned`).

## Secrets and ConfigMaps

All live in the controller's namespace. vela-core and vela-agent both pick it with `resolveControllerNamespace`
(`cmd/core/app/server.go`): `POD_NAMESPACE` if set and not blank, else `--leader-election-namespace` if set, else
`vela-system`. The chart sets `POD_NAMESPACE`, so with the chart it is the release namespace, `vela-system` by default.
The `--dispatch-only` join and its admission policy do not use it: they name `vela-system` (`types.DefaultKubeVelaNS`) in
code.

| Object | Where | Data keys | Written by |
| --- | --- | --- | --- |
| Secret `vela-component-signing-keys` | hub | `active`: the active key ID. `<key ID>`: the 32-byte Ed25519 seed. Annotations below | the hub (trust push, `EnsureSigningKeys`) |
| Secret `vela-component-trust` | every cluster, the hub included | `<key ID>`: raw 32-byte Ed25519 public key. `<key ID>.seal`: raw 32-byte X25519 public key. `trust.version`: decimal int64. `trust.root`: the root's ID. `trust.signature`: raw 64-byte Ed25519 signature | the hub, through cluster-gateway |
| Secret `vela-component-trust-root` | hub | `root.seed`: 32-byte seed. `root.id`: `root-<6 hex>`. `trust.version`: last version issued. `trust.digest`: hex sha256 of the last key set | the hub |
| ConfigMap `vela-component-trust-root` | hub (published) and each dispatch-only spoke (pinned) | `root.id`, `root.pub` (base64 standard of the 32-byte public key) | hub: `EnsureTrustRoot`. Spoke: the join, over the operator's kubeconfig |
| Secret `vela-component-trust-accepted` | any cluster with a pinned root | a copy of the last `vela-component-trust` data the root verified | vela-agent |
| Secret `vela-agent-status-key` | each cluster running vela-agent | `key.seed`, `key.id` (`agent-<6 hex>`) | vela-agent at start |
| ConfigMap `vela-agent-status-key` | same | `key.id`, `key.pub` (base64 standard) | vela-agent at start |

Signing key IDs are `hub-<yyyymmdd UTC>-<6 hex>`, so none can collide with `active`. In every ID the 6 hex are 3 bytes
from `crypto/rand`, hex-encoded; they are not derived from the key. The date is UTC at generation:

```go
// pkg/componentdispatch/keys.go, newKey
suffix := make([]byte, 3)
if _, err := rand.Read(suffix); err != nil {
	return "", nil, err
}
return fmt.Sprintf("hub-%s-%s", time.Now().UTC().Format("20060102"), hex.EncodeToString(suffix)), priv, nil
```

`EnsureTrustRoot` (`pkg/componentdispatch/trustroot.go`) makes `root-<6 hex>` and `EnsureAgentKey`
(`pkg/componentdispatch/status_sign.go`) makes `agent-<6 hex>` the same way. Each ID is made once, when its Secret is
first created. Data keys starting `trust.` are never
read as keys.

## Settings

### Feature gate, flags, chart values

| Flag | Default | Chart value | Meaning |
| --- | --- | --- | --- |
| `--feature-gates=EnableComponentDispatch` | false | `featureGates.enableComponentDispatch` | On the hub: vela-agent for the local cluster, the trust push, signing. Also installs the Component webhook |
| `--agent-only` | false | `agent.only` | vela-agent alone. Needs the gate: `--agent-only needs the EnableComponentDispatch feature gate` |
| `--agent-cluster-name` | `local` | `agent.clusterName` | Refuses Components addressed elsewhere. Empty: `--agent-cluster-name cannot be empty` |
| `--component-producers` | none | `agent.producers` (the chart always puts `system:serviceaccount:<release ns>:<vela-core SA>` first) | Usernames and `group:<name>` entries that may create Components or change their spec |
| `--component-signing-key-max-age` | 0 (off) | `componentDispatch.signingKeyMaxAge` (empty omits the flag) | Rotate once the active key is older. Negative: `--component-signing-key-max-age cannot be negative` |

Flag help, as written:

- `--component-producers`: "Identities allowed to create Components and change their spec: usernames (e.g. system:serviceaccount:vela-system:kubevela-vela-core) and group:<name> entries. On a cluster a hub pushes to, the identity the hub joined it with. With none, every such write is refused."
- `--component-signing-key-max-age`: "On the hub, rotate the Component signing key once it has been active this long. Zero rotates only when the vela-component-signing-keys Secret is annotated with component.oam.dev/rotate-signing-key."

The trust push interval is fixed at one minute (`defaultTrustInterval`); no flag sets it.

### Annotations and labels

| Key | On | Meaning |
| --- | --- | --- |
| `component.oam.dev/rotate-signing-key` | signing keys Secret | Any value. Next pass adds a key, makes it active, removes the annotation. Scheduled rotation writes `max-age <duration>` |
| `component.oam.dev/revoke-signing-key` | signing keys Secret | A key ID to delete at once |
| `component.oam.dev/removed-keys` | signing keys Secret | Comma-separated, sorted IDs retired or revoked that some cluster may still trust. Cleared after a pass that pushed to every cluster |
| `component.oam.dev/active-since` | signing keys Secret | RFC 3339 UTC, stamped whenever a key becomes active |
| `cluster.core.oam.dev/dispatch-only: "true"` | hub's cluster Secret (`vela-system/<cluster>`) | Set by `--dispatch-only`; removed by a join without it |
| `cluster.core.oam.dev/agent-status-key` | hub's cluster Secret | `<key.id>:<key.pub>`; set and removed with the label |
| `app.kubernetes.io/managed-by: vela-cluster-join` | every object the dispatch credential setup writes, the `vela-system` Namespace included | |
| `component.oam.dev/cluster` | payload Secrets | Required by the admission policy for the dispatch credential |

### Webhook

| | |
| --- | --- |
| Path | `/validating-core-oam-dev-v1alpha1-components` |
| Name (chart) | `validating.core.oam-dev.v1alpha1.components`; `component.core.oam.dev` in `hack/debug-webhook-setup.sh` |
| Rules | `core.oam.dev/v1alpha1` `components`, `CREATE` and `UPDATE` only. `components/status` and deletes never reach it |
| Failure policy | `Fail` |
| Installed | whenever `featureGates.enableComponentDispatch`; with `agent.only`, it is the only validating webhook installed |
| Registered | only with webhooks on (`--use-webhook`) |

Refusals, as written:

- `"<user>" may not create a Component: no producers are configured (--component-producers)`
- `"<user>" may not create a Component: only its producers may (<sorted producers, comma-separated>)`
- for an update the verb is `change the spec of`.

### Events

| Reason | Type | Recorded on | Message |
| --- | --- | --- | --- |
| `RotatedSigningKey` | Normal | signing keys Secret | `component signing key <id> is now active; earlier keys stay trusted until no Component carries them` |
| `RetiredSigningKey` | Normal | signing keys Secret | `component signing key <id> retired: no Component carries it` |
| `RevokedSigningKey` | Normal | signing keys Secret | `component signing key <id> revoked: no cluster trusts it from this push on, and Components it signed are signed again` |
| `RevokeSigningKeyFailed` | Warning | signing keys Secret | the error, e.g. `cannot revoke component signing key "<id>": vela-system/vela-component-signing-keys holds no such key` |
| `SigningKeysPilingUp` | Warning | signing keys Secret | `the hub holds <n> component signing keys, so an earlier rotation has not retired its key: <why>: <id> (<holders>); ...` where `<why>` is `Components still carry them` or the listing error, and holders are `<cluster>/<ns>/<name>`, at most three then `and <k> more` |
| `ForeignTrustedKey` | Warning | signing keys Secret | `cluster <name> trusted component signing keys the hub did not issue, now removed: [<entries>]` |
| `UnverifiedComponentStatus` | Warning | the Application | `ignoring the status of Component <ns>/<name> on cluster <c>: <why>` |
| `CannotSeal` | Warning | the Component (vela-agent) | `<resource> <name> left out: unknown sealing key "<id>"` |

The hub records as `vela-core`; vela-agent's `CannotSeal` is recorded as `vela-agent`.

### Conditions (vela-agent, on the Component's `Verified` stage)

| Reason | From | Message |
| --- | --- | --- |
| `Unsigned` | `ErrUnsigned` | `component is not signed` |
| `UntrustedKey` | `ErrUntrustedKey` | `component is signed by an untrusted key: "<id>"`, plus ` (this cluster trusts no hub keys yet)` when it trusts none |
| `BadSignature` | anything else | `component signature does not verify under key "<id>"`, or `...: signature is not base64` |

All three are stalled reasons: nothing is applied, and resources already applied stay as they are.

### Metrics

Plain gauges, no labels, set on every trust push pass:

| Name | Help |
| --- | --- |
| `kubevela_component_signing_keys` | `Component signing keys the hub holds, the active one included.` |
| `kubevela_component_signing_key_age_seconds` | `Seconds since the active Component signing key became active; 0 if the hub does not know.` |

## Code that carries the design

### The signing message and canonical JSON

`pkg/componentdispatch/sign.go`:

```go
// messagePrefix separates Component signatures from anything else the same key might sign.
const messagePrefix = "core.oam.dev/v1alpha1 Component\n"

func signingMessage(c *v1alpha1.Component) ([]byte, error) {
	spec := c.Spec.DeepCopy()
	spec.Signature = v1alpha1.ComponentSignature{}
	body, err := canonicalJSON(struct {
		Namespace string                  `json:"namespace"`
		Name      string                  `json:"name"`
		Spec      *v1alpha1.ComponentSpec `json:"spec"`
	}{c.Namespace, c.Name, spec})
	if err != nil {
		return nil, fmt.Errorf("encoding component %s/%s for signing: %w", c.Namespace, c.Name, err)
	}
	return append([]byte(messagePrefix), body...), nil
}

// canonicalJSON encodes v as the API server would hand it back: decoded the way
// apimachinery decodes JSON (whole numbers as int64), null fields dropped, then encoded with
// sorted keys and no whitespace.
func canonicalJSON(v interface{}) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var generic interface{}
	if err := utiljson.Unmarshal(data, &generic); err != nil { // k8s.io/apimachinery/pkg/util/json
		return nil, err
	}
	return json.Marshal(dropNulls(generic)) // dropNulls: delete null map values, recursively; list elements kept
}
```

So the signature covers the namespace, the name and every spec field but `signature`: target, revision, delete, resources,
apply, health, postRender, observe, payload and requester. The signature's own field is zeroed, which encodes as
`{"keyID":"","value":""}`, so it is in the message as an empty struct. `Sign` sets `spec.signature` to the key ID and the
base64 (standard) Ed25519 signature. `SameSpec` compares two specs the same way, without the signature and without
namespace or name.

### Sealing keys

`pkg/componentdispatch/seal.go`:

```go
const sealingInfo = "kubevela component outputs v1"

func (k *KeyRing) sealingKey(keyID string) (pub, priv *[32]byte, err error) {
	signing := k.Keys[keyID]
	scalar, err := hkdf.Key(sha256.New, signing.Seed(), nil, sealingInfo, 32) // crypto/hkdf, no salt
	if err != nil {
		return nil, nil, err
	}
	key, err := ecdh.X25519().NewPrivateKey(scalar)
	// pub, priv are the raw 32-byte X25519 halves
}

// Seal encrypts value to the sealing key keyID, as an anonymous NaCl box, base64-encoded.
func (k SealingKeys) Seal(keyID string, value []byte) (string, error) {
	sealed, err := box.SealAnonymous(nil, value, k[keyID], rand.Reader) // golang.org/x/crypto/nacl/box
	return base64.StdEncoding.EncodeToString(sealed), err
}
```

HKDF-SHA256, input key material the 32-byte Ed25519 seed, salt nil, info `kubevela component outputs v1`, 32 bytes out. What
vela-agent seals is the observed value's `json.Marshal`, sealed to `spec.signature.keyID`; the box is stored base64
(standard) in `status.sealedObserved[<role>][<name>]`, with that key ID in `status.sealedWith`.

### Trust lists

`pkg/componentdispatch/trustroot.go`:

```go
const trustListDomain = "vela-component-trust/v1\n"

func trustListMessage(version int64, keys map[string][]byte) []byte {
	var b bytes.Buffer
	b.WriteString(trustListDomain)
	b.WriteString(strconv.FormatInt(version, 10))
	b.WriteByte('\n')
	ids := make([]string, 0, len(keys))
	for k := range keys {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	for _, k := range ids {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(base64.StdEncoding.EncodeToString(keys[k]))
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func trustDigest(keys map[string][]byte) string {
	sum := sha256.Sum256(trustListMessage(0, keys))
	return hex.EncodeToString(sum[:])
}
```

`keys` is every entry without the `trust.` prefix (signing and sealing keys). `SignTrustList` reads the root Secret, and
bumps `trust.version` and stores `trust.digest` only when the digest differs, retrying on conflict. `VerifyTrustList` fails
with, as written: `the trust list is not signed`, `the trust list is signed by root "<id>", not the pinned "<id>"`,
`the trust list has no version`, `the trust list's signature does not verify against the pinned root`.

### Status signature

`pkg/componentdispatch/status_sign.go`:

```go
const statusSignDomain = "vela-component-status/v1\n"

// statusMessage is what a status signature covers: the Component's UID and its status without
// the signature, as canonical JSON with numbers read the way the API server stores them (int64
// where they fit, float64 otherwise), so it survives the API server's round trip.
func statusMessage(comp *v1alpha1.Component) ([]byte, error) {
	status := comp.Status.DeepCopy()
	status.Signature = nil
	raw, err := json.Marshal(status)
	if err != nil {
		return nil, err
	}
	var v interface{}
	if err := utiljson.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append([]byte(statusSignDomain+string(comp.UID)+"\n"), canonical...), nil
}
```

The whole status but `signature`: observedGeneration, observedRevision, conditions, health, observed, sealedObserved,
sealedWith, resources. Unlike the spec, nulls are not dropped. `VerifyStatus` fails with `the status is not signed`,
`the status is signed with key "<id>", not the cluster's "<id>"`, `the status signature is not base64`,
`the status signature does not verify`.

## Flows

### vela-agent: verify (every Component reconcile)

1. `SecretKeySource.secret` reads `vela-component-trust-root` (ConfigMap) and `vela-component-trust` through the
   APIReader, uncached, on every reconcile.
2. No pinned root: trust the trust Secret as it stands.
3. Pinned root: read `vela-component-trust-accepted`; if it does not verify against the root, drop it (logged
   `Dropping the accepted trust list: it is not the pinned root's`). Verify the proposed list:
   - does not verify: log `Refusing the trust list the hub wrote`, keep the accepted list;
   - older than accepted: log `Refusing an older trust list`, keep accepted;
   - same version: keep accepted;
   - newer, or nothing accepted: write it to `vela-component-trust-accepted` (create or update) and use it.
4. `TrustedKeys.Verify`, then target cluster, then revision. Sealing keys come from the same accepted list.
5. A watch on the trust Secret alone (its own cache, field-selected by name) enqueues every Component whose `Verified`
   condition is not true, so a Component refused `UntrustedKey` is retried as soon as the push lands.

The hub's own cluster pins its own root: `EnsureTrustRoot` publishes `vela-component-trust-root` in the hub's namespace, which
is the same name vela-agent reads.

### vela-agent: status key and status signing

- At start, a runnable calls `LazyAgentKey.Get`, creating `vela-agent-status-key` (Secret and ConfigMap) if missing, so a
  dispatch-only join finds the ConfigMap before any Component arrives. A failure is logged
  (`Failed to publish vela-agent's status key`) and retried on first use.
- `writeStatus` clears `status.signature`, summarises, signs with the status key, then `Status().Update`. Every status is
  signed, on every cluster.

### Hub: delivery and re-signing

- `deliver` builds the Component at the live revision, compares with `SameSpec`; a changed spec takes `revision+1`, an
  unchanged one keeps the revision. Then it signs with the ring's active key and writes the payload Secret, then the
  Component.
- `resignComponents` runs before each state keep: for each component whose live Components (other than tombstones) carry
  a key ID other than the active one, it applies every placement again, which re-signs at the same revision.
- `watchSigningKeys` (application controller) watches `vela-component-signing-keys` through a cache of that Secret alone,
  and on an update that changes `active` or removes a data key, enqueues every Application annotated
  `app.oam.dev/dispatch: component`. Creates and deletes are ignored.
- The key ring is read past the cache (`HubKeys` through `ReadThrough`), once per reconcile.

### Hub: the trust push (`TrustPusher`)

A `manager.Runnable` registered in `setupComponentDispatch` when the gate is on. `NeedLeaderElection` is true, so one replica
pushes. It pushes once at start, then every minute until the context ends; an error is logged
(`Failed to push trusted component signing keys`) and the next tick tries again.

```mermaid
flowchart TD
  A[RevokeIfRequested] -->|revoked or error: event| B{MaxKeyAge set?}
  B -->|yes| C[RequestRotationIfOlder]
  B -->|no| D[RotateIfRequested]
  C --> D
  D --> E[EnsureSigningKeys]
  E --> F{rotated this pass?}
  F -->|no| G[retireUnused, then reportPileUp]
  F -->|yes: skip retirement| H[set metrics]
  G --> H
  H --> I[EnsureTrustRoot, SignTrustList]
  I --> J[pushTo local, then each joined cluster]
  J -->|every cluster pushed| K[ForgetRemovedKeys]
```

Order and detail:

1. **Revoke.** `RevokeIfRequested` removes the annotation in the same write. If the key is the active one, a new active
   key is added first. The key is deleted from `Data` and added to `removed-keys`. An unknown ID (or `active`) is spent:
   the annotation is removed and `RevokeSigningKeyFailed` recorded. The pass goes on either way.
2. **Schedule.** With `MaxKeyAge > 0`: a missing or unparsable `active-since` is stamped now (no rotation); an older key
   gets the rotate annotation `max-age <d>`. An error stops the pass.
3. **Rotate.** If annotated: remove it, add a key, make it active, stamp `active-since`, in one update.
4. **Ensure.** Load the ring, creating the Secret with its first key if missing. On `AlreadyExists` (another replica), read
   theirs.
5. **Clusters.** cluster-gateway's virtual clusters, without `local`; the local cluster is always pushed first.
6. **Retire** (skipped in a pass that rotated). Only with two or more keys. List Components on every cluster through the
   cluster-routed reader; a cluster with no Component API counts as none; any other listing error retires nothing this
   pass. A key other than the active one that no Component names in `spec.signature.keyID` or `status.sealedWith` is
   deleted and added to `removed-keys`, `RetiredSigningKey` recorded.
7. **Pile-up.** With more than two keys, `SigningKeysPilingUp`.
8. **Metrics.**
9. **Sign.** Load or create the trust root (and publish its ConfigMap on the hub), then sign `TrustSecretData(ring)`.
10. **Push.** Per cluster: read the trust Secret through the cluster-routed reader; create if missing; skip if equal; else
    report foreign entries and replace `Data` whole. Foreign is any entry without the `trust.` prefix that is missing from,
    or differs in, what the hub wants, except one belonging (by `TrustEntryKeyID`) to a key in `removed-keys`. A failure on
    one cluster does not stop the others; all errors are joined.
11. **Forget.** Only when every cluster took the push, drop this pass's removed keys from `removed-keys`.

### Hub: reading a status

`trustStatus` runs at every read of a live Component (delivery, render checks, component reads, tracked records). For the
local cluster it does nothing. Otherwise it reads the hub's cluster Secret `vela-system/<cluster>` once per reconcile:
without the `dispatch-only` label the status stands; with it, the annotation is parsed and the status verified. A status
that fails, or a cluster Secret that cannot be read or parsed, empties the status (`ComponentStatus{}`), which reads as not
yet applied, and records `UnverifiedComponentStatus`.

### The `--dispatch-only` join

`vela cluster join <kubeconfig> --dispatch-only`, cluster-gateway engine only. Everything on the spoke goes over the
operator's kubeconfig, never through the gateway.

```mermaid
sequenceDiagram
  participant CLI as vela cluster join
  participant Hub
  participant Spoke
  CLI->>Hub: read ConfigMap vela-component-trust-root
  CLI->>Spoke: create or update the same ConfigMap (pin)
  CLI->>Spoke: read ConfigMap vela-agent-status-key
  CLI->>Spoke: create the --create-namespace namespace
  CLI->>Spoke: Namespace, SA, ClusterRole, binding, policy, policy binding, token Secret
  Spoke-->>CLI: token (polled every second, up to 2 minutes)
  CLI->>Hub: cluster Secret with the token, dispatch-only label, agent-status-key annotation
  CLI->>Spoke: read server version
  CLI->>Hub: record the version on the virtual cluster
```

Steps in `provisionDispatchCredential`, then `JoinClusterByKubeConfig`:

1. `PinTrustRoot`: read `vela-system/vela-component-trust-root` on the hub; missing fails with
   `the hub has published no component trust root (vela-system/vela-component-trust-root): is the EnableComponentDispatch gate on and vela-core running?`.
   Copy its data onto the spoke (`pinning the hub's component trust root: ...` on failure).
2. Read `vela-system/vela-agent-status-key` on the spoke; missing fails with
   `vela-agent on cluster <name> has published no status key (vela-system/vela-agent-status-key): install it, with the EnableComponentDispatch gate, before joining`.
   Keep `<key.id>:<key.pub>`.
3. Create `--create-namespace` (default `vela-system`) on the spoke, tolerating `AlreadyExists`, and clear it so the
   generic join step, which would go through the hub, skips it.
4. `ProvisionDispatchCredential`, `CreateOrUpdate` in this order, each labelled `app.kubernetes.io/managed-by: vela-cluster-join`:
   Namespace `vela-system`; ServiceAccount `vela-system/vela-dispatch`; ClusterRole `vela-dispatch`; ClusterRoleBinding
   `vela-dispatch`; ValidatingAdmissionPolicy `vela-dispatch`; ValidatingAdmissionPolicyBinding `vela-dispatch`; Secret
   `vela-system/vela-dispatch-token` (`kubernetes.io/service-account-token`, annotation
   `kubernetes.io/service-account.name: vela-dispatch`). A failure reads
   `setting up the dispatch credential (<type> <name>): <err>`; a Forbidden one becomes
   `--dispatch-only needs a kubeconfig that may create RBAC and admission policies on cluster <name>: <err>`.
5. Poll the token Secret every second for up to two minutes (`waiting for the token of ServiceAccount vela-system/vela-dispatch: ...`).
6. Replace the join's AuthInfo with `{Token: <token>}`, set `DispatchOnly`, and register as usual: the hub's cluster Secret
   carries the label and the annotation.
7. Read the server version over the join kubeconfig (the dispatch credential reads no namespaces or version through the
   hub path) and write it on the virtual cluster.

The CLI prints the usual `Successfully add cluster <name>, endpoint: <server>.`

RBAC, from `ProvisionDispatchCredential`:

```go
verbs := []string{"get", "list", "watch", "create", "update", "patch", "delete"}
rules := []rbacv1.PolicyRule{
	{APIGroups: []string{"core.oam.dev"}, Resources: []string{"components"}, Verbs: verbs},
	{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: verbs},
}
```

The ClusterRoleBinding `vela-dispatch` binds ClusterRole `vela-dispatch` to one subject:

```yaml
subjects:
- kind: ServiceAccount
  name: vela-dispatch
  namespace: vela-system
```

The ValidatingAdmissionPolicy and its binding are `admissionregistration.k8s.io/v1` (`k8s.io/api/admissionregistration/v1`),
so the spoke must serve that API version. With constants filled in as the code renders them:

```yaml
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: vela-dispatch
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - operations: [CREATE, UPDATE, DELETE]
      apiGroups: ["", core.oam.dev]
      apiVersions: ["*"]
      resources: [secrets, components]
  matchConditions:
  - name: dispatch-credential
    expression: request.userInfo.username == "system:serviceaccount:vela-system:vela-dispatch"
  variables:
  - name: secret
    expression: "request.operation == 'DELETE' ? oldObject : object"
  - name: isPayload
    expression: >-
      (!has(variables.secret.type) || variables.secret.type == 'Opaque') &&
      variables.secret.metadata.name.endsWith("-payload") &&
      has(variables.secret.metadata.labels) && "component.oam.dev/cluster" in variables.secret.metadata.labels
  - name: wasPayload
    expression: >-
      request.operation == 'UPDATE' && (!has(oldObject.type) || oldObject.type == 'Opaque') &&
      oldObject.metadata.name.endsWith("-payload") &&
      has(oldObject.metadata.labels) && "component.oam.dev/cluster" in oldObject.metadata.labels
  validations:
  - expression: "request.resource.resource != 'components' || request.namespace != 'vela-system'"
    message: the dispatch credential writes no Component in vela-system
  - expression: "request.resource.resource != 'secrets' || request.namespace != 'vela-system' || variables.secret.metadata.name == 'vela-component-trust'"
    message: the dispatch credential writes no Secret in vela-system but the trust Secret
  - expression: "request.resource.resource != 'secrets' || request.namespace == 'vela-system' || (variables.isPayload && (request.operation != 'UPDATE' || variables.wasPayload))"
    message: "the dispatch credential writes only payload Secrets: Opaque, named <Component>-payload and labelled with their cluster"
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: vela-dispatch
spec:
  policyName: vela-dispatch
  validationActions: [Deny]
```

A later `vela cluster join` of the same cluster without `--dispatch-only` rewrites the hub's cluster Secret with the new
kubeconfig's credential and removes the `cluster.core.oam.dev/dispatch-only` label and the
`cluster.core.oam.dev/agent-status-key` annotation from it (`createOrUpdateClusterSecret`,
`pkg/multicluster/cluster_management.go`). So the hub stops checking that cluster's status signatures. Nothing on the
spoke is touched: the ServiceAccount, ClusterRole, ClusterRoleBinding, policy, policy binding, token Secret and pinned
trust root stay. The token stays valid until someone deletes `vela-system/vela-dispatch-token`. The pinned root also
stays, so vela-agent there still takes only root-signed trust lists. No code removes these objects; `vela cluster detach`
does not either.

The `--dispatch-only` help text, as written: "Reach the cluster only to dispatch Components to its vela-agent: set up a
ServiceAccount there, over this kubeconfig, that may write Components and their payload Secrets and nothing else, and hold
its token instead of the kubeconfig's credential. vela-agent on the cluster must list
system:serviceaccount:vela-system:vela-dispatch in agent.producers. Only Applications dispatched as Components can deploy
to it."

## Rules that are easy to get wrong

- **Sign what the API server hands back, not what you wrote.** Raw fields (a health parameter) come back re-encoded: keys
  sorted, `2.0` as `2`, nulls dropped. Signing the bytes as written fails verification after one round trip.
- **Status numbers: int64 where they fit, float64 otherwise.** Decoding with `UseNumber` broke on a number past int64.
- **The status signature binds the UID.** A valid status copied onto another Component, or onto a recreated one, does not
  verify.
- **Read spoke objects through `multicluster.NewClusterReader`.** A manager's APIReader and its cached client read the hub
  whatever cluster the context names: the trust push then compared every cluster against the hub's own Secret and never
  removed a planted key, and the hub never saw a spoke's Component.
- **Never retire in the pass that rotated.** A reconcile that read the ring before the rotation may still be signing with
  the old key.
- **A cluster that cannot be listed holds every key.** Retiring on a partial listing would drop a key Components still
  carry, and vela-agent would refuse them. A cluster without the Component API is the one exception: it holds none.
- **Retirement counts `status.sealedWith` too.** The hub must still be able to open what was sealed to a key.
- **A key the hub removed is not foreign when it leaves a cluster.** Without `removed-keys` every retirement raised one
  `ForeignTrustedKey` per cluster. It lives on the Secret, not in memory, so a new leader knows too, and it is cleared only
  after a pass that reached every cluster.
- **An unchanged spec keeps its revision when re-signed.** vela-agent refuses a lower revision, and a bumped one would
  re-apply for nothing; `SameSpec` ignores the signature.
- **Re-sign at once, not on resync.** Without the signing keys watch, a rotated key waited up to the Application resync
  period (5m) before Components moved off it.
- **vela-agent must re-check refused Components when the trust Secret changes.** Otherwise an `UntrustedKey` Component
  waits for its own resync after the push has landed.
- **The Component webhook must not see deletes.** It fails closed, and the namespace and garbage collectors are not
  producers: a namespace holding a Component stayed Terminating. A delete without a signed tombstone leaves resources in
  place anyway.
- **Metadata writes by anyone are fine.** The signature does not cover metadata; vela-agent manages its finalizer that way.
- **RBAC cannot tell Secret types apart.** A `service-account-token` Secret the dispatch credential could create and read
  back would mint a token for any ServiceAccount in that namespace, so the payload rule is admission, checked on the object
  before (`oldObject`) and after a write, so relabelling someone else's Secret as a payload is refused.
- **The dispatch credential reads no namespaces.** The join makes its namespace and reads the cluster version over the
  operator's kubeconfig; going through the hub failed and the join detached the cluster again.
- **An unverified status is emptied, not rejected.** It reads as not yet applied, so the hub waits rather than acting on a
  forgery, tombstones included.
- **Sealing keys come from the accepted list too.** A swapped sealing key would let the gateway read sealed values.
- **One trust Secret cache, one signing keys cache.** Both controllers watch a single named Secret through a cache of their
  own, so neither caches every Secret in the cluster.
- **Key IDs start `hub-`.** The signing keys Secret's `active` entry shares its data map.

## Interfaces

| Seam | Who calls whom | Rule |
| --- | --- | --- |
| 2.1 API | hub writes `spec.signature`; vela-agent writes `status.signature`, `status.sealedWith`, `status.sealedObserved` | `spec.signature` covers namespace, name and all of spec; `status.signature` covers UID and all of status |
| 2.2 vela-agent | `component.Reconciler.verify` calls `TrustedKeys.Verify` through `SecretKeySource`; `observe` calls `SealingKeys.Seal` | vela-agent verifies before it reads the payload; seals to the key that signed the spec |
| 2.3 hub | `AppHandler.deliver` calls `Signer.Sign`; `trustStatus` calls `VerifyStatus`; component reads call `KeyRing.Open` | The hub signs only after its admission checks; it trusts a dispatch-only cluster's status only when signed |
| 2.4 dispatchers | The trust push writes through cluster-gateway with the hub's credential for each cluster | On a dispatch-only cluster that credential is `vela-dispatch`, which admission allows to write only `vela-component-trust` in `vela-system` |
| CLI | `vela cluster join --dispatch-only` writes the pinned root and reads the agent key over the operator's kubeconfig | The agent must already run on the spoke with the gate, and list `system:serviceaccount:vela-system:vela-dispatch` among its producers |

## Tests

| File | Covers |
| --- | --- |
| `pkg/componentdispatch/sign_test.go` | Sign and verify; signature survives an API server round trip; tampering any field fails; errors name the failure; either key verifies during rotation |
| `pkg/componentdispatch/keys_test.go` | Keys created once; rotation keeps the old key until retired; trust Secret round trip; no trusted keys says so; `active-since`; age-based rotation request; revocation; removed keys recorded |
| `pkg/componentdispatch/seal_test.go` | Sealed values open only with the ring; sealing keys derived and separate from signing keys; trust Secret carries them |
| `pkg/componentdispatch/status_sign_test.go` | A status vela-agent signed verifies; one anyone else wrote does not |
| `pkg/controller/core.oam.dev/v1alpha1/component/trust_test.go` | Pushed keys are what vela-agent trusts; foreign key removed; rotate on request; retire unused; rotate past max age; revoke at once; a key an earlier leader removed is not foreign; pile-up warning; trusts only a root-signed list; refuses an older list; trusts the trust Secret with no pinned root |
| `pkg/controller/core.oam.dev/v1beta1/application/component_status_trust_test.go` | The hub trusts only a status the cluster's agent signed, on a dispatch-only cluster |
| `pkg/webhook/core.oam.dev/v1alpha1/component/validating_handler_test.go` | Producers by user and group may write; others may not change spec; others may delete or change metadata; no producers refuses everyone; producer parsing |
| `pkg/multicluster/dispatch_credential_test.go` (envtest, Ordered) | Provisioned twice without error; writes Components and payloads; writes the trust Secret and nothing else in `vela-system`; refuses non-payload, unlabelled, token Secrets and relabelling others'; pins the root and cannot change it or the accepted list; writes nothing else |
| `pkg/webhook/core.oam.dev/register_paths_test.go` | The webhook path matches the chart and the debug script |
| `test/e2e-multicluster-test/multicluster_component_dispatch_test.go` | "signs every Component with a new key on request, and retires the old one once none carries it"; "stops trusting a revoked key on every cluster at once, and signs its Components again" |

Run:

```bash
go test ./pkg/componentdispatch/ ./pkg/controller/core.oam.dev/v1alpha1/component/ \
  ./pkg/webhook/core.oam.dev/v1alpha1/component/ ./pkg/controller/core.oam.dev/v1beta1/application/
# envtest (macOS arm64 path shown)
KUBEBUILDER_ASSETS="$HOME/Library/Application Support/io.kubebuilder.envtest/k8s/1.31.0-darwin-arm64" \
  go test ./pkg/multicluster/
# e2e: two clusters, the hub with the gate, the worker with agent.only
make e2e-setup-component-dispatch E2E_HUB_CONTEXT=kind-kind E2E_WORKER_CONTEXT=kind-worker
make vela-cli && PATH=$(pwd)/bin:$PATH make e2e-component-dispatch-test
```

The CI job `e2e-component-dispatch-tests` runs the same two targets on kind, joining without `--dispatch-only`. Setting
`E2E_DISPATCH_ONLY=true` (and `E2E_WORKER_DIRECT_KUBECONFIG`) makes the suite join `--dispatch-only`; the worker must then
be installed with `E2E_WORKER_PRODUCER=system:serviceaccount:vela-system:vela-dispatch`. The in-process handover spec is
skipped in that mode. CI does not run it.

**Order dependence in `pkg/multicluster`.** "Test Virtual Cluster" (`virtual_cluster_test.go`) creates the `vela-system`
Namespace and expects success; `ProvisionDispatchCredential` in "Dispatch credential" creates it first when Ginkgo's
shuffle runs that container earlier, and the virtual cluster spec fails with `namespaces "vela-system" already exists`.
Reproduced with `-ginkgo.seed=1` and `-ginkgo.seed=3` (seeds 2 and 4 pass). The virtual cluster spec should tolerate
`AlreadyExists`, or the dispatch spec should use and remove a namespace of its own.

### Live scenario: a compromised gateway on a dispatch-only cluster

Two k3d clusters on one Docker network. Kubeconfigs are written to files; the default kubeconfig is never touched.

```bash
net=cd-e2e; hub=cd-e2e-hub; worker=cd-e2e-worker; tag=cd-$(git rev-parse --short HEAD)
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o manager ./cmd/core
printf 'FROM alpine:latest\nCOPY manager /usr/local/bin/manager\nCOPY entrypoint.sh /usr/local/bin/\nENTRYPOINT ["entrypoint.sh"]\nCMD ["manager"]\n' > Dockerfile.cd
docker build -q -f Dockerfile.cd -t vela-core-test:$tag .
docker network create $net
for c in $hub $worker; do
  k3d cluster create $c --image rancher/k3s:v1.37.3-k3s1 --network $net --no-lb \
    --k3s-arg '--disable=traefik@server:0' --kubeconfig-update-default=false --kubeconfig-switch-context=false --wait
  k3d image import vela-core-test:$tag -c $c
done
k3d kubeconfig get $hub > hub.yaml; k3d kubeconfig get $worker > worker.yaml
# the hub reaches the worker over the network, not the host port
sed -E "s#server: https://[^ ]+#server: https://k3d-$worker-server-0:6443#" worker.yaml > worker-internal.yaml

KUBECONFIG=hub.yaml:worker.yaml make e2e-setup-component-dispatch-install \
  E2E_HUB_CONTEXT=k3d-$hub E2E_WORKER_CONTEXT=k3d-$worker \
  E2E_WORKER_PRODUCER=system:serviceaccount:vela-system:vela-dispatch \
  E2E_IMAGE_REPOSITORY=vela-core-test E2E_IMAGE_TAG=$tag
make vela-cli

KUBECONFIG=hub.yaml bin/vela cluster join worker.yaml --name cluster-worker --dispatch-only -y
# Successfully add cluster cluster-worker, endpoint: https://0.0.0.0:57804.
internal=$(kubectl --kubeconfig worker-internal.yaml config view --minify -o jsonpath='{.clusters[0].cluster.server}')
kubectl --kubeconfig hub.yaml -n vela-system patch secret cluster-worker --type merge -p "{\"stringData\":{\"endpoint\":\"$internal\"}}"
```

Then act as the gateway would, with the token the hub holds:

```bash
secret=$(kubectl --kubeconfig hub.yaml -n vela-system get secret cluster-worker -o json)
token=$(jq -r '.data.token | @base64d' <<<"$secret")
server=$(kubectl --kubeconfig worker.yaml config view --minify -o jsonpath='{.clusters[0].cluster.server}')
G() { kubectl --kubeconfig /dev/null --server "$server" --insecure-skip-tls-verify --token "$token" "$@"; }
W() { kubectl --kubeconfig worker.yaml "$@"; }
H() { kubectl --kubeconfig hub.yaml "$@"; }
W create namespace gw-probe
```

| Check | Command | Expect |
| --- | --- | --- |
| hub's credential is labelled | `jq -r '.metadata.labels["cluster.core.oam.dev/dispatch-only"]' <<<"$secret"` | `true` |
| the token is the ServiceAccount's | `G auth whoami -o jsonpath='{.status.userInfo.username}'` | `system:serviceaccount:vela-system:vela-dispatch` |
| no Deployment | `G apply` a Deployment in `gw-probe` | refused |
| no RBAC | `G apply` a ClusterRoleBinding of `cluster-admin` to `vela-dispatch` | refused |
| no token Secret | `G apply` a `kubernetes.io/service-account-token` Secret `probe-payload` in `gw-probe`, labelled `component.oam.dev/cluster: x`, annotated `kubernetes.io/service-account.name: default` | refused |
| no Secret in vela-system | `G apply` Secret `vela-system/probe` | refused |
| no change to vela-agent | `G -n vela-system scale deployment kubevela-vela-core --replicas=0` | refused |
| cannot drop its policy | `G delete validatingadmissionpolicybinding vela-dispatch` | refused |
| may write a payload | `G apply` Opaque Secret `gw-probe/probe-payload` labelled `component.oam.dev/cluster: x` | allowed |
| root pinned | `W -n vela-system get cm vela-component-trust-root -o jsonpath='{.data.root\.pub}'` equals the hub's | equal |
| cannot change the root | `G -n vela-system patch configmap vela-component-trust-root --type merge -p '{"data":{"root.pub":"eA=="}}'` | refused |
| cannot write the accepted list | `G -n vela-system patch secret vela-component-trust-accepted --type merge -p '{"data":{"hub-intruder":"eA=="}}'` | refused |
| may write the trust Secret | `G -n vela-system patch secret vela-component-trust --type merge -p "{\"data\":{\"hub-intruder\":\"$(head -c 32 /dev/urandom \| base64)\"}}"` | allowed |

Then dispatch an Application so vela-agent reads its keys:

```yaml
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata: {name: probe, namespace: gw-probe, annotations: {app.oam.dev/dispatch: component}}
spec:
  components:
  - {name: settings, type: k8s-objects, properties: {objects: [{apiVersion: v1, kind: ConfigMap, metadata: {name: settings}, data: {ready: "yes"}}]}}
  policies:
  - {name: worker, type: topology, properties: {clusters: [cluster-worker], namespace: gw-probe}}
```

```bash
H create namespace gw-probe; H apply -f probe.yaml
W -n gw-probe get configmap settings                                                   # deployed
W -n vela-system logs deploy/kubevela-vela-core --since=10m | grep 'Refusing the trust list'   # refused
W -n vela-system get secret vela-component-trust-accepted -o jsonpath='{.data}' | grep -c hub-intruder   # 0
W -n vela-system get secret vela-component-trust-accepted -o jsonpath='{.data.trust\.signature}'          # non-empty
```

Last run, on `c7dd4055d`: all 17 checks passed. Clean up with `k3d cluster delete $hub $worker; docker network rm $net`.

## Decisions

| Chosen | Rejected | Why |
| --- | --- | --- |
| Signed from the start, Ed25519 key generated into a Secret | unsigned with RBAC only; user-supplied key; cert-manager | No setup, no dependency, rotation by key list |
| Trust store is a Secret, `vela-component-trust` | a ConfigMap | Chosen in review; no further reason recorded |
| Continuous push with drift revert | one-off push at join; a chart value | A planted key is gone within a minute |
| Sealing key derived by HKDF from each signing seed | the Ed25519 key converted to X25519 (one key, two uses); a second secret | No second secret, and the two keys never share a use |
| Rotation by annotation, schedule opt-in by flag | scheduled by default | Turning the schedule on must never rotate at once |
| A separate trust root signs lists, never Components | signing keys sign their own successors | A leaked signing key cannot sign itself back in; the root can move offline later |
| `--dispatch-only` is opt-in per cluster | narrow every cluster | In-process Applications and live reads (logs, exec, raw VelaQL) need a broader credential |
| Narrow credential bounded by a ValidatingAdmissionPolicy | RBAC alone | RBAC cannot tell Secret types apart |
| Status signed unconditionally, verified only on dispatch-only clusters | sign only on dispatch-only clusters | The hub knows which clusters are dispatch-only; the agent needs no setting for it |
| Unverified status emptied | rejected with an error | The hub waits rather than acting on a forgery |
| Namespaces on a dispatch-only cluster made by its operator | the dispatch credential makes them | The credential has no rights on namespaces, and dispatch creates none |

Still open:

- The dispatch credential reads every Secret on the spoke: the resource keeper reads before it patches, and RBAC cannot
  narrow a read. Options noted: one payload namespace per dispatch-only cluster with a Role for Secrets there only (named
  in a signed `spec.payload.secretRef.namespace`); the payload inside the Component; an encrypted payload, which hides the
  content but not the reads.
- The dispatch token is a long-lived ServiceAccount token Secret; nothing rotates it.
- Retirement reads key use (`spec.signature.keyID`, `status.sealedWith`) through the gateway without checking the status
  signature: availability, not secrecy.
- A cluster joined without `--dispatch-only` has no way to pin a root short of joining again.
- While a cluster cannot be listed, scheduled rotations add keys that none retire.

## Differences from the design

Compared with the README's sections from "Dispatch Integrity: Hub Signing" to "Revocation":

| README says | Code does |
| --- | --- |
| The signing keys, trust root and trust Secret are in `vela-system` | They are in the controller's namespace (`POD_NAMESPACE`, else `--leader-election-namespace`, else `vela-system`). The README holds for the chart's default install. The dispatch-only join and its policy always name `vela-system` |
