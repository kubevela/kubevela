> ⚠️ **Early concept draft.** This KEP is an early-stage exploration. It is **incomplete and may be inaccurate**, its direction is unsettled, and it should not be relied upon for implementation or as a description of committed behaviour. Expect substantial change.

# KEP-2.5: Credential Model & Token Rotation

**Status:** Drafting (Not ready for consumption)
**Parent:** [vNext Roadmap](../README.md)
The build reference, with the files, types, flows, settings, messages and tests as built, is [implementation.md](implementation.md).

Communication between hub and spoke is entirely hub-initiated. The hub reads and writes to spoke clusters via cluster-gateway; the spoke never opens a connection to the hub. The spoke "responds" to hub requests by writing to its own local API, which the hub reads back through cluster-gateway. No persistent outbound connection from spoke to hub is required.

| Direction | Mechanism |
|---|---|
| Hub → spoke | cluster-gateway (kubectl proxy) |
| Spoke → hub | Spoke writes to local API; hub reads via cluster-gateway |

## Bootstrap — Spoke Registration

When a spoke is registered from the hub (using a kubeconfig provided by the operator):

1. Hub generates an **ECDH keypair** (P-256) for the spoke relationship
2. Both sides perform a key agreement to derive a **shared AES-256-GCM symmetric key** — neither side transmits this secret; both independently compute the same value from the keypair material
3. Hub stores the derived symmetric key and the spoke's public key in `vela-system/spoke-credential-<spoke-name>` on the hub
4. Hub writes its own public key to the spoke via the bootstrap kubeconfig as `vela-system/hub-credential`
5. Spoke derives the same shared symmetric key locally and stores it alongside the hub public key
6. The bootstrap kubeconfig is discarded after registration — all subsequent communication uses cluster-gateway with the registered credential

The shared AES-256-GCM symmetric key is the **long-lived bootstrap credential**. It persists across token rotation cycles and is only refreshed via an explicit re-registration flow (see Bootstrap Credential Refresh below).

## Token Rotation Protocol

The hub drives all token rotation. A request/response Secret on the spoke serves as the message bus — the hub writes a request, the spoke updates it with a response, the hub reads it back via cluster-gateway.

**Step 1 — Hub initiates:**
1. Hub generates a fresh **RSA-OAEP keypair** (2048-bit) for this rotation cycle
2. Hub constructs: `{ newPublicKey: <RSA public key>, requestId: <uuid>, issuedAt: <timestamp> }`
3. Hub encrypts the payload with the **shared AES-256-GCM symmetric key**
4. Hub writes the encrypted payload to the spoke: `vela-system/token-rotation-<requestId>` labelled `oam.dev/hub-request: token-rotation`

**Step 2 — Spoke processes:**
1. Spoke watches for Secrets labelled `oam.dev/hub-request: token-rotation` on its local API
2. Spoke decrypts the payload using its copy of the shared AES-256-GCM symmetric key
3. Spoke generates or rotates the cluster-gateway access token
4. Spoke encrypts the new token with the hub's **new RSA public key** from the payload — the token is now only readable by the holder of the matching private key
5. Spoke writes `{ encryptedToken: <RSA-encrypted token>, requestId: <uuid>, respondedAt: <timestamp> }` back to the same Secret

**Step 3 — Hub collects:**
1. Hub watches the request Secret via cluster-gateway, detects response fields present
2. Hub decrypts the token with its **new RSA private key**
3. Hub stores the new token in `vela-system/spoke-credential-<spoke-name>`
4. Hub deletes the request Secret from the spoke
5. Hub logs the rotation event for audit

The fresh RSA keypair per rotation cycle provides **forward secrecy on token delivery** — compromise of one cycle's private key cannot expose tokens from any other cycle.

## Rotation Has a Circular Dependency

The rotation request travels to the spoke **through cluster-gateway**, which needs a currently valid credential to reach it. So the channel that repairs an expired credential is the same channel the expired credential gates.

A single failed rotation is harmless, since the old token is still valid and the next attempt succeeds. Sustained failure is not: once the credential expires, there is no in-band way to deliver a new one, and recovery means manual re-registration against every affected spoke. That turns a transient outage on the rotation path into an operational incident proportional to fleet size.

This needs designing for rather than discovering. Rotation must begin far enough before expiry that the retry budget exceeds any plausible outage, and the alert has to fire on *rotation failing*, not on the credential having expired. By then the channel is gone.

---

## Secret Lifecycle & Audit

Request Secrets are deleted from the spoke immediately after the hub reads and stores the response. The hub-side audit trail is maintained via structured controller logs:

```
INFO  token-rotation  spoke=prod-eu requestId=abc123 status=initiated
INFO  token-rotation  spoke=prod-eu requestId=abc123 status=response-received respondedAt=...
INFO  token-rotation  spoke=prod-eu requestId=abc123 status=complete secret-deleted=true
```

## Bootstrap Credential Refresh

If the long-lived shared symmetric key needs manual rotation the operator triggers a re-registration flow — providing a fresh kubeconfig, repeating the ECDH key agreement, and overwriting the symmetric key on both sides. Existing token rotation resumes using the new symmetric key on the next scheduled cycle.

## Cryptographic Primitives

| Purpose | Algorithm | Rationale |
|---|---|---|
| Bootstrap key agreement | ECDH (P-256) | Standard, no key transmission required |
| Request/response envelope | AES-256-GCM | Fast authenticated symmetric encryption |
| Token delivery | RSA-OAEP (2048-bit) | Token readable only by hub even if symmetric key is later compromised |
| Key material storage | Kubernetes Secret | Standard; can be KMS-backed (see Open Questions) |

## Dispatch Integrity: Hub Signing

Every `Component` the hub dispatches is signed. vela-agent verifies the signature before it applies anything, and refuses on failure: there is no fail-open mode. Signing gives provenance; it is separate from keeping the payload private ([KEP-2.1](../2.1-core-api/README.md#payload)).

### What is signed

The Component's namespace and name, and every `Component.spec` field but `signature`: target cluster, revision, tombstone flag, resource index with per-resource sha256, apply options, health, PostDispatch traits (`postRender`), observations (`observe`), payload reference and payload sha256, and the requester. The signature and its key ID sit in `spec.signature`, outside what they cover. The signed message is `core.oam.dev/v1alpha1 Component\n` followed by the canonical JSON below.

The signed bytes are canonical JSON as the API server hands an object back (keys sorted, whole numbers as integers, null fields dropped), so a Component still verifies after a round trip through the API server rewrites its raw fields. Namespace and name are covered so a valid Component copied elsewhere in the same cluster does not verify.

| Attack | Defence |
|---|---|
| Create a Component directly | Unsigned or badly signed Components are refused. Admission also refuses writes from anyone but the configured producers. The chart puts vela-core's service account first; the flag alone has no default, and then every write is refused |
| Keep a valid payload, flip a plaintext field (e.g. `takeOver: true`) | The whole spec is signed |
| Copy a valid Component into another namespace or under another name | Namespace and name are signed |
| Swap or edit the payload Secret | Its sha256 is in the signed spec; the controller re-hashes what it reads |
| Replay a Component signed for another cluster | `spec.target.cluster` is signed; the controller refuses anything not addressed to it |
| Replay an older Component (forced rollback) | `spec.revision` is signed and monotonic; the controller refuses anything lower than it last applied |
| Delete a Component to garbage-collect what it manages | Resources are collected only on a signed tombstone ([KEP-2.2](../2.2-spoke-controller/README.md#deletion)) |
| Use dispatch to write what the requester may not on the target cluster | `spec.requester` is signed, and vela-agent applies as it |
| Dispatch what the Application may not write (`vela-system`, a cluster-scoped kind nobody granted) | The hub runs its admission checks on every resource before it signs ([KEP-2.3](../2.3-hub-controller/README.md#dispatching-component-crs)). PostDispatch outputs rendered on the spoke are not checked until the spoke's apply policy exists |
| Compromise cluster-gateway | On a cluster joined `--dispatch-only`: the gateway holds a credential for Components and their payloads only, cannot change what vela-agent trusts, and cannot forge a Component's status ([below](#a-compromised-cluster-gateway)). On any other cluster, not defended |

**What signing does not cover.** A compromised hub or signing key. And anyone who may legitimately create Applications on the hub: they get whatever they render that the hub's admission checks admit and, with authentication on, that the target cluster lets them write, correctly signed. Spoke-side guardrails ([KEP-2.3](../2.3-hub-controller/README.md)) are what bound that. The signature proves *where* a request came from, not that it is *allowed*.

### The signing key

An Ed25519 key pair, generated by vela-core into the Secret `vela-component-signing-keys` in `vela-system` on first use: the first trust push pass or the first delivery, whichever comes first. Each key has an ID, `hub-<yyyymmdd>-<6 hex>`, carried on every Component it signs.

### Sealing keys

Some values vela-agent reports back must not be readable by whoever can read a Component: a `$(component.<name>)` read of a resource whose kind is `Secret` ([KEP-2.2](../2.2-spoke-controller/README.md#observations)). A `+sensitive` marker for other paths is proposed, not built. vela-agent seals those to the hub.

Each signing key has a sibling X25519 **sealing key**, derived from the signing seed with HKDF-SHA256 under its own label. The hub holds no second secret, and the two keys are never the same key used two ways. The public half travels in the trust Secret beside the signing key, as `<key ID>.seal`, and is pushed, rotated and retired with it.

vela-agent seals each sensitive value to the sealing key of the key that signed the Component (`spec.signature.keyID`), as an anonymous NaCl box, and records that key ID in `status.sealedWith`. Only the hub can open it. A key is retired only once no Component carries its ID, so the hub can always open what was sealed to it.

Sealing gives confidentiality, not authenticity. On a cluster joined `--dispatch-only`, vela-agent signs the whole status with a key of its own ([below](#a-compromised-cluster-gateway)); on any other, the hub cannot prove which agent wrote a value, as for every other status field.

### Trust: the hub keeps it pushed

Each vela-agent trusts a list of hub public keys (and their sealing keys), held in the Secret `vela-component-trust` in `vela-system` in its own cluster. The hub **continuously reconciles** that list onto every joined cluster: it writes the current keys, reads them back each pass, and reverts any drift, recording a `ForeignTrustedKey` warning event on the hub's signing keys Secret when it finds a key it did not issue.

Trust therefore rests on write access to `vela-system` in the target cluster. Anyone with that access can already change vela-agent itself, so the list is no weaker than what it protects. Pull delivery is proposed, not built. Under it, where the hub cannot write to the spoke, the list would travel the same way Components do.

### A compromised cluster-gateway

Everything above holds for a compromised hub's peers, not for a compromised cluster-gateway. The trust list travels through the gateway, and the gateway's credential on each spoke is whatever the join gave it, usually admin: it can write its own key into the list, or skip Components altogether, and it proxies every status read the hub makes. Fixing one without the others buys nothing, so a cluster is hardened as a whole, by joining it with `vela cluster join --dispatch-only`. A cluster joined otherwise behaves as described above.

| | What the join and vela-agent do |
|---|---|
| R1: trust is rooted at the join | The hub holds a **trust-root** Ed25519 key in `vela-component-trust-root` in `vela-system`, publishing its public half in a ConfigMap of the same name. The join copies that ConfigMap to the spoke over the operator's kubeconfig, never through the gateway. The hub reads its own published ConfigMap as pinned, so the hub's own vela-agent trusts only root-signed lists too |
| R2: the root signs every trust list | Each list the hub pushes carries `trust.version`, `trust.root` and `trust.signature`, over a domain line `vela-component-trust/v1`, the version, and the sorted keys with each value base64-encoded. The root's Secret keeps the last version and a digest of the keys, so the version goes up only when the keys change. With a root pinned, vela-agent takes signing and sealing keys only from the last list the root signed, kept in `vela-component-trust-accepted`, and refuses an unsigned list, one from another root, or one older than it holds |
| R3: the gateway's credential is narrow | The hub holds a token for the `vela-system/vela-dispatch` ServiceAccount in place of the join kubeconfig. Its RBAC is a ClusterRole with all verbs on Components and Secrets, cluster-wide; a ValidatingAdmissionPolicy holds it to Components outside `vela-system`, to Opaque `<name>-payload` Secrets carrying `component.oam.dev/cluster` before and after each write, and to the trust Secret. It cannot write the pinned root, the accepted list, RBAC, webhooks or vela-agent. The join labels what it writes, the spoke's `vela-system` Namespace included, `app.kubernetes.io/managed-by: vela-cluster-join` |
| R4: status is signed | vela-agent signs each status it writes with its own Ed25519 key (`vela-agent-status-key`), over the Component's UID and the status as canonical JSON (nulls kept), into `status.signature`. The join records the public half on the hub's cluster Secret; the hub empties any status from that cluster that does not verify, so it reads as not yet applied, and records an `UnverifiedComponentStatus` event |

Only the root signs trust lists, so a leaked signing key cannot sign itself back in; a leaked root needs the cluster joined again. The root never signs Components, so it can move offline later. RBAC cannot tell Secret types apart, which is why R3 is an admission policy: a `kubernetes.io/service-account-token` Secret the credential could create and read back would yield a token for any ServiceAccount in its namespace.

What it costs: the dispatch credential serves dispatched Applications only. In-process Applications and live reads (logs, exec, raw VelaQL) need another credential, and a dispatch-only cluster's namespaces are made by its own operator. vela-agent must list `system:serviceaccount:vela-system:vela-dispatch` among its producers.

Still open:

- The dispatch credential can read every Secret on the spoke: the resource keeper reads before it patches, and RBAC cannot narrow a read by label.
- The dispatch token is a long-lived ServiceAccount token, outside any rotation: the [Token Rotation Protocol](#token-rotation-protocol) above is not built, and the signing-key rotation below never covered tokens.
- Retirement reads which keys are in use (`spec.signature.keyID`, `status.sealedWith`) through the gateway without checking the status signature, so a forged answer could make the hub hold a key longer or retire it early: availability, not secrecy.

### Rotation

On request or on a schedule, with an overlap window:

1. An operator annotates `vela-component-signing-keys` with `component.oam.dev/rotate-signing-key`. On its next pass the trust push generates a new key, makes it the active one, removes the annotation and pushes both keys everywhere.
2. The application controller watches the signing keys Secret and, once another key is active, reconciles every dispatched Application, which re-signs its Components with the new key at the same revision, since the spec is unchanged.
3. On a later pass, a key that is not active and that no Component on any cluster is signed with, or has sealed values to (`status.sealedWith`), is retired: deleted from the signing keys and dropped from every cluster's trust. A cluster the hub cannot list holds every key in use; a cluster without the Component API holds none.

With `--component-signing-key-max-age` set (off by default), the trust push sets the same annotation itself once the active key has been active for longer, going by `component.oam.dev/active-since` on the signing keys Secret. A Secret without that annotation starts its clock when first seen, so turning the schedule on never rotates at once. While a cluster cannot be listed, scheduled rotations add keys that none retire until it can.

The hub holds the active key and, during a rotation, the one it replaces. When it holds more, an earlier rotation has not retired its key: the trust push records a `SigningKeysPilingUp` warning on the signing keys Secret, naming each old key and the Components that carry it (or the cluster it could not list), and reports `kubevela_component_signing_keys` and `kubevela_component_signing_key_age_seconds`.

The keys the hub retired or revoked, until every cluster has dropped them, are listed in `component.oam.dev/removed-keys` on the signing keys Secret, so their leaving a cluster's trust is never reported as foreign, whichever replica pushes next.

### Revocation

A key that may have leaked cannot wait for its Components to move off it. An operator annotates `vela-component-signing-keys` with `component.oam.dev/revoke-signing-key: <key ID>`, and on its next pass the trust push:

1. makes a new key active first, if the revoked key is the active one;
2. deletes the revoked key, whatever still carries it, removes the annotation, and pushes, so no cluster trusts the key from then on;
3. and, as a key has left the Secret, the application controller reconciles every dispatched Application, which re-signs its Components with the active key.

Until a Component is re-signed, vela-agent refuses its spec (`UntrustedKey`) and leaves its applied resources as they are. Values sealed to the revoked key cannot be opened by the hub until vela-agent observes them again and seals them to the new one. A request naming a key the hub does not hold is spent, and recorded as a `RevokeSigningKeyFailed` warning.
