# SpokeCluster examples

## Two credential arms

A SpokeCluster gets its credential in one of two ways. `spec.credential.type` says which, and only the matching arm may be set.

```yaml
# kubeconfig: a kubeconfig you put in a Secret
spec:
  credential:
    type: kubeconfig
    kubeconfig:
      secretRef:
        name: spoke-a-kubeconfig     # namespace and key are optional
---
# credentialProvider: a provider resolves the credential when it is needed
spec:
  credential:
    type: credentialProvider
    credentialProvider:
      name: aws                      # any registered provider; "kubeconfig" is reserved
      config:                        # provider-defined; the provider publishes the schema
        clusterName: spoke-b
        region: us-west-2
        roleArn: arn:aws:iam::222222222222:role/vela-spoke-b
        externalId: us-west-2/111111111111/hub1/vela-system/credential-provider-aws
```

| Arm | Who resolves the credential | What is stored on the hub |
|---|---|---|
| `kubeconfig` | vela-cluster-core, from the kubeconfig in your Secret | A gateway Secret with the endpoint, the CA and the token or client certificate from the kubeconfig |
| `credentialProvider` | A credential provider pod, which cluster-gateway calls when it proxies a request | A gateway Secret with the provider name and its config. No credential, no endpoint, no CA |

`vela cluster spokes list` and `show` print the arm in the AUTH column: `kubeconfig`, or `provider:<name>`.

## The thing to understand first: there are two Secrets

They are easy to conflate and they have opposite ownership.

| | Credential Secret | Gateway Secret |
|---|---|---|
| Who creates it | You, or `vela cluster spokes create` | The controller |
| Where | The SpokeCluster's own namespace (`secretRef.namespace` must match if set) | The cluster-gateway Secret namespace, `vela-system` by default |
| Name | Whatever you choose | Same as the SpokeCluster's name |
| Contents | A kubeconfig under key `kubeconfig` | kubeconfig arm: `endpoint`, `ca.crt`, and either `token` or `tls.crt`/`tls.key`. Provider arm: `provider` and `provider-config` |
| Applies to | The `kubeconfig` arm only | Every SpokeCluster |
| Example file | `00-credential-secret-kubeconfig.yaml` | `99-gateway-secret-reference.yaml` (reference only, do not apply) |

For the `kubeconfig` arm you create the kubeconfig Secret yourself. That Secret is the input, not the cluster-gateway registration. The controller reads it, checks the credential, and writes a second Secret that cluster-gateway actually consumes. Its data keys (`endpoint`, `ca.crt`, `token` or `tls.crt`/`tls.key`, and `proxy-url` when set) and its credential-type label are the same as in a Secret that `vela cluster join` writes, so cluster-gateway and other readers treat both alike. What differs is metadata: the controller adds the owner and deletion-policy annotations and the three ownership labels described below, and `vela cluster join` and `vela cluster rename` refuse to overwrite a Secret that has the owner annotation.

For the `credentialProvider` arm you create **no Secret at all**, and the hub stores no credential. The controller writes a gateway Secret with only the provider name and the config, as canonical JSON (labels `cluster.core.oam.dev/cluster-credential-type: Provider` and `cluster.core.oam.dev/cluster-endpoint-type: Const`). `vela cluster list` shows `Const`, the value of that label, in its ENDPOINT column for such a spoke. The real endpoint is in `status.clusterInfo.apiServerEndpoint`, and `vela cluster spokes list -o wide` (or `kubectl get spc -o wide`) shows it. When cluster-gateway proxies a request it asks the provider for the endpoint, the CA and a short-lived credential, and keeps the answer in memory. For AWS the provider assumes the spoke's role with the external ID, calls `eks:DescribeCluster`, and mints an EKS token. The AWS identity (Pod Identity or IRSA, chosen per spoke with `identity`) is bound to the provider's ServiceAccount, not to vela-cluster-core.

Every gateway Secret the controller writes, for both arms, carries two annotations, `spokecluster.core.oam.dev/owner: <namespace>/<name>` and `spokecluster.core.oam.dev/deletion-policy: detach|orphan`, and three ownership labels: `app.kubernetes.io/managed-by: vela-cluster-core`, `spokecluster.core.oam.dev/name: <SpokeCluster name>` and `spokecluster.core.oam.dev/namespace: <SpokeCluster namespace>`. Existing Secrets get them at the next reconcile, and labels that others set stay on the Secret. A SpokeCluster name longer than 63 characters does not fit in a label value, so that Secret has no name label. To list the gateway Secrets of all SpokeClusters:

```bash
kubectl get secrets -n vela-system -l app.kubernetes.io/managed-by=vela-cluster-core --show-labels
```

The labels are for selectors. The owner annotation is what the adopt guard, the janitor and `vela cluster join` read: a Secret without it counts as manually joined, and a SpokeCluster refuses to take it over.

## Credential providers

A provider is installed from its own chart, in the cluster-gateway Secret namespace, and is not part of the vela-core chart. cluster-gateway needs the `ClusterCredentialProviders` feature gate (`multicluster.clusterGateway.credentialProviders.enabled=true`) and an image that knows the `Provider` credential type.

For AWS, the provider is `credential-provider-aws` (chart `charts/credential-provider-aws` in the aws-auth-provider repository). The full sequence, with the values file, is in `04-credential-provider-aws-install.yaml`:

```bash
helm upgrade --install vela-core charts/vela-core -n vela-system --create-namespace \
  --set featureGates.enableClusterInfrastructure=true \
  --set multicluster.clusterGateway.credentialProviders.enabled=true

# Pod Identity: bind the hub role to the provider's ServiceAccount before the install
aws eks create-pod-identity-association --cluster-name hub1 \
  --namespace vela-system --service-account credential-provider-aws \
  --role-arn arn:aws:iam::111111111111:role/vela-credential-provider-podid

helm install credential-provider-aws <path to charts/credential-provider-aws> \
  -n vela-system -f 04-credential-provider-aws-install.yaml

kubectl -n vela-system get lease credential-provider-aws
kubectl -n vela-system get secret cluster-credential-provider-aws
```

The values that matter:

| Value | Example | Why |
|---|---|---|
| `allowedRoles` | `arn:aws:iam::222222222222:role/vela-{cluster}` | The roles a spoke config may name. `{cluster}` becomes the SpokeCluster name, so each spoke can use only its own role |
| `defaultIdentity` | `podIdentity` | The identity for a spoke whose config sets no `identity`. Empty (the default) means `irsa` when `irsa.roleArn` is set, else `podIdentity` |
| `irsa.roleArn` | `arn:aws:iam::111111111111:role/vela-credential-provider-irsa` | The IRSA hub role. The chart also mounts a projected `sts.amazonaws.com` token and sets `AWS_ROLE_ARN` and `AWS_WEB_IDENTITY_TOKEN_FILE`, which IRSA needs when the ServiceAccount also has a Pod Identity association |
| `replicas` | `2` | Only the leader (the holder of the Lease `credential-provider-aws`) serves; the other takes over |
| `gateway.serviceAccount` | `kubevela-cluster-gateway` | The only caller the provider accepts |

The IAM roles and trust policies are in `12-aws-iam-trust-policies.md`, the external ID convention in `03-spokecluster-aws.yaml`, and the spoke-side mapping of the role to a Kubernetes group in `13-eks-spoke-authorization.yaml`.

At startup the provider writes its registration: a Secret named `cluster-credential-provider-<name>`, labelled `cluster.core.oam.dev/cluster-credential-provider: <name>`, in the cluster-gateway Secret namespace. It holds the provider's address, its CA, the protocol versions it speaks and `schema.json`, an OpenAPI v3 schema (with optional CEL rules) for `config`. vela-cluster-core and cluster-gateway read registrations from the same namespace, the one set by `--cluster-gateway-secret-namespace` (the chart sets the release namespace).

`config` is free-form in the CRD, so a new provider or a new field needs no CRD change. It is checked three times:

- at admission, by the vela-cluster-core webhook against `schema.json`. When the provider is not registered, or two registrations claim the name, the SpokeCluster is admitted with a warning.
- by cluster-gateway before every call to the provider, so a gateway Secret written by hand is checked too.
- by the provider on every call.

The webhook compiles `schema.json` with the CEL library of the Kubernetes version vela-cluster-core is built against, which is older than cluster-gateway's. A schema that uses newer CEL functions (for example `isSemver()` or `format.dns1123Label()`) does not compile here: the SpokeCluster is admitted with a warning that the registration has an unusable `schema.json`, and the config is checked by cluster-gateway and the provider instead.

`credentialProvider.name` must be a DNS label and cannot be `kubeconfig`. A SpokeCluster may not be named `cluster-credential-provider-<anything>`: its gateway Secret would take the name of a provider registration. vela-cluster-core never writes or deletes a Secret that carries the registration label.

A provider spoke reports on `CredentialValid` with these reasons: `ProviderPending` until the first answer, `ProviderResolved` when it works, and on failure `ProviderNotRegistered`, `ProviderIncompatible`, `ProviderUnavailable`, `AccessDenied`, `ConfigInvalid`, `ConfigRefNotFound` or `FeatureDisabled`. The message names the provider and carries cluster-gateway's message.

## Shared config: `configFrom`

Settings that many spokes share can live in a ConfigMap or a Secret in the SpokeCluster's namespace. Each spoke then gives only what differs. See `11-spokecluster-provider-configfrom.yaml`.

```yaml
credentialProvider:
  name: aws
  configFrom:                        # merged in list order
  - configMapRef:
      name: aws-account-222222222222 # key defaults to "config"
  - secretRef:
      name: team-a-aws
      key: aws
  config:                            # inline keys win
    clusterName: spoke-c
```

- vela-cluster-core merges the `configFrom` items in order, then the inline `config`. Objects merge key by key; lists and scalars are replaced. The value under each key is a YAML or JSON object.
- The schema check and `provider-config` use the merged result. cluster-gateway reads only the gateway Secret and never follows a reference.
- References stay in the SpokeCluster's namespace. A missing object or key gives `CredentialValid=False` with reason `ConfigRefNotFound`; the webhook admits the SpokeCluster with a warning.
- A changed ConfigMap is picked up at once for every SpokeCluster that refers to it. So is a changed Secret in the cluster-gateway namespace. In any other namespace a changed Secret is picked up at the next probe (every `probeIntervalSeconds`, 30 s by default): vela-cluster-core does not watch Secrets outside the cluster-gateway namespace, and re-reads a referenced Secret on every pass.
- A `secretRef` is for teams that keep shared settings in Secrets. Its values still end up in `provider-config`, so the merged config must not hold a credential.

## Probe and inventory

Every `probeIntervalSeconds` (10 to 600, default 30) vela-cluster-core sends `GET /apis` to the spoke through cluster-gateway, with `probeTimeoutSeconds` (1 to 120, default 10) as its deadline. `/apis` needs authentication on EKS, k3s and most other clusters, so a good answer proves the credential works, not only that the API server is up. The round trip is `status.clusterInfo.latencyMillis`. A failed probe gives `Connected=False` with reason `ProbeFailed`; for a provider spoke whose provider refused, `CredentialValid=False` names the provider's reason instead.

`kubectl get spokeclusters` prints `STATUS VERSION PLATFORM READY NODES CPU% MEM% MODE AGE`. `-o wide` prints `STATUS CLOUD LATENCY LAST PROBE VERSION PLATFORM REGION READY NODES CPU% CPU MEM% MEMORY SYNCED MODE AUTH ENDPOINT AGE`: how a spoke is doing, what it is, its size and load, how the hub reaches it. `vela cluster spokes list` uses the same order after `NAME NAMESPACE`, with `AUTH` in the default view and without `AGE`. The used CPU and memory are in `status.clusterInfo` and in `vela cluster spokes show`.

After a successful probe, vela-cluster-core reads the spoke's inventory into `status.clusterInfo`: cluster ID (the UID of `kube-system`), Kubernetes version, nodes (total, ready, by zone, OS/arch, kubelet and runtime versions), CPU and memory capacity, allocatable and usage, allocatable pod slots and running pods. Every value comes from the spoke's API server through cluster-gateway; no cloud API is called. The read runs at most once per `--inventory-interval` (chart value `clusterCore.inventoryInterval`, default `5m`; `0s` reads on every probe), and every read has the spoke's probe timeout as its deadline.

What the hub identity needs on the spoke is in `09-spoke-least-privilege-rbac.yaml`: `get` on `/apis` (the probe), `get` on `/version`, `get` on namespace `kube-system`, `list` on nodes and pods, and `list` on `nodes` in `metrics.k8s.io`. Usage comes from `metrics.k8s.io`, so **metrics-server is required on every spoke**.

Four reasons are specific to the inventory:

| Reason | Condition | Meaning |
|---|---|---|
| `MetricsUnavailable` | `InfoSynced=False` | The `metrics.k8s.io` node list failed: metrics-server is missing, or the hub identity has no `list` on it (a refusal is reported here too, not as `InventoryForbidden`). Nodes and capacity are still reported; usage is not |
| `InventoryForbidden` | `InfoSynced=False` | The spoke refused `/version`, namespace `kube-system`, the node list or the pod list. Bind the rules from `09-spoke-least-privilege-rbac.yaml`. The spoke stays `Connected` |
| `InventoryTooLarge` | `InfoSynced=False` | The spoke has more than 100 000 nodes or running pods, which the inventory does not count past. Retried once per inventory interval |
| `ClusterIDChanged` | `Connected=False`, `InfoSynced=False` | The spoke answered with a different `kube-system` UID than before: its endpoint now reaches another cluster. The previous `clusterInfo` is kept |

`ClusterIDChanged` clears in one of two ways. Any change to the SpokeCluster `spec` (for example a new `secretRef`, or a bump of `probeIntervalSeconds` if the new cluster is the one you want) makes the next inventory the new reference. Or the old cluster answers again, which is seen at the next inventory read that succeeds. A failed probe or a failed inventory read does not clear it. A kubeconfig spoke whose source Secret was re-pointed at a new cluster on purpose therefore needs a spec change too, because editing the Secret alone does not change the spec. While `ClusterIDChanged`, `InventoryForbidden` or `InventoryTooLarge` stands, the inventory is still read only once per inventory interval.

Every list is paged, 500 items a page and at most 200 pages, with the probe timeout as the deadline of each page; a spoke with more than 100 000 nodes or running pods reports `InfoSynced=False` with reason `InventoryTooLarge` and is read again once per inventory interval. Each inventory read as a whole is also bounded to one minute. On a large spoke the pod count is the most expensive read, so pods are listed as metadata only.

## Provider spoke settings and cloud status

Three annotations tune a `credentialProvider` spoke (see `14-spokecluster-settings-annotations.yaml`). Each is a Go duration. For each setting the annotation wins, then the cluster-gateway flag of the same name (`--token-refresh-interval`, `--describe-interval`, `--ca-retention`; chart values `multicluster.clusterGateway.credentialProviders.tokenRefreshInterval`, `.describeInterval` and `.caRetention`), then the built-in default. The two intervals are at least `1m`:

| Annotation | What it sets | Built-in default |
|---|---|---|
| `cluster.core.oam.dev/token-refresh-interval` | How often cluster-gateway renews the token | 80% of the token life |
| `cluster.core.oam.dev/describe-interval` | How often it calls `DescribeCluster` (endpoint, CA, cloud status) | `5m` |
| `cluster.core.oam.dev/ca-retention` | How long an old CA stays trusted after a new one appears; `0` drops it at once | `168h` |

```yaml
metadata:
  annotations:
    cluster.core.oam.dev/token-refresh-interval: 5m
    cluster.core.oam.dev/describe-interval: 10m
    cluster.core.oam.dev/ca-retention: 72h
```

The token refresh interval is never longer than 80% of the token's life: a longer value is ignored (cluster-gateway logs it once) and the 80% point is used. An EKS token lives 14 minutes, so the default renewal comes after about 11 minutes, and the annotation can only make it sooner.

They are annotations, not spec fields, so a change makes no new generation. vela-cluster-core still reacts to the change and copies them to the same annotations on the gateway Secret (never as data keys); removing one from the SpokeCluster removes it from the Secret. The webhook refuses a value that is not a Go duration, a token refresh interval or describe interval below `1m`, and a negative CA retention (cases 16 to 18 in `08-invalid-examples.yaml`). With the webhook off such a value is stored, and cluster-gateway ignores one that does not parse. A kubeconfig spoke ignores them, and its gateway Secret never carries them. The webhook still checks them on a kubeconfig spoke, so a value is already valid if the spoke later moves to a credential provider.

cluster-gateway shows the last `DescribeCluster` answer on the `ClusterGateway` object, and vela-cluster-core copies it to `status.cloud` in each inventory pass, and once per inventory interval while the probe fails. It does not call the cloud itself. A kubeconfig spoke has no `status.cloud`.

```yaml
status:
  cloud:
    phase: Ready          # Ready, Updating, Degraded, Unavailable, Unknown
    version: "1.36"
    issues: []            # code, message, severity
    observedAt: <RFC 3339 time of the answer>
```

`status.cloud` is the control plane as the cloud sees it; `status.clusterInfo` is what the spoke itself reports. `14-spokecluster-settings-annotations.yaml` ends with a full sample of both. `kubectl get spc -o wide` and `vela cluster spokes list -o wide` show the phase in the CLOUD column, and `vela cluster spokes show` prints a Cloud block.

## What the kubeconfig must look like

vela-cluster-core is stricter than `kubectl`. The controller applies every check below when it registers the spoke. The admission webhook, when it can read the referenced Secret, checks only the user of the current context (no `exec` block, no pasted EKS token, an embedded token or client certificate and key); it does not run the cluster checks (CA, `tls-server-name`, `insecure-skip-tls-verify`, endpoint and proxy URL), so those failures show up on the SpokeCluster status, not at admission. From `pkg/spokecluster/credential/kubeconfig.go`:

- The `current-context` is used. It must exist, and its cluster and user must resolve.
- `certificate-authority-data` must be **inline**. A file-path `certificate-authority` is rejected, because the path refers to the machine that produced the kubeconfig, not the hub controller.
- Auth must be an **embedded** `token`, or an embedded `client-certificate-data` plus `client-key-data`. A user with an `exec` block is rejected, also when it has an embedded token or certificate next to it, and so is a pasted EKS token (prefix `k8s-aws-v1.`), which nothing can renew. When the exec command is `aws`, `aws-iam-authenticator`, `gke-gcloud-auth-plugin` or `kubelogin`, the error names the provider to use instead. File-path credentials are rejected.
- `tls-server-name`, if set, must equal the endpoint host (case-insensitive). cluster-gateway always derives the verified ServerName from the endpoint, so a differing value is rejected at registration rather than producing a spoke that registers and then fails every handshake.
- The cluster `server` must be `https` and must not target hub-internal DNS (`*.svc`, `*.cluster.local`, `kubernetes.default…`) or cloud metadata/link-local addresses (`169.254.0.0/16`, loopback, Azure `168.63.129.16`, AWS IMDS IPv6). IPv6 unique local (`fc00::/7`) and site-local (`fec0::/10`) addresses are always refused too, because hub Service ranges on IPv6 clusters usually live there. RFC1918 endpoints (for example k3d Docker IPs) and public cloud API hostnames (for example `*.eks.amazonaws.com`) are allowed by default; set `clusterCore.spokeEndpoint.denyPrivate=true` to also refuse RFC1918/CGNAT, for the server and for a kubeconfig `proxy-url`. DNS is re-checked on every reconcile (including credential-cache hits); if it later resolves into a blocked range the controller revokes the gateway Secret. Without a dial-time check, a short window remains between that revoke and cluster-gateway's next dial. A cluster-gateway build with `--spoke-dial-policy` closes it: the gateway checks the IP address it connects to and refuses an address in a blocked range (loopback, link-local and cloud metadata with `metadata`; also the private ranges with `private`) there, with a 403 `DialDenied` status. Set `multicluster.clusterGateway.spokeDialPolicy` (`metadata` or `private`) when the gateway image has the flag; with `clusterCore.spokeEndpoint.denyPrivate=true` the chart passes `private` by itself once `credentialProviders.enabled` or `manageServingCert` is on, because those already need such a build.
- `insecure-skip-tls-verify: true` is rejected. cluster-gateway treats a missing `ca.crt` as skip-verify, so connect requires inline `certificate-authority-data` and refuses to drop the trust anchor.
- A kubeconfig with neither `certificate-authority-data` nor a usable CA path is likewise rejected (file-path CAs are already refused separately).
- Prefer a credential provider such as `aws` (short-lived credentials, nothing stored) over a static kubeconfig. When a kubeconfig is unavoidable, use a projected ServiceAccount token or a short-lived client cert. vela-cluster-core reads JWT `exp` and client-cert `NotAfter` and sets `NextRefresh` two minutes earlier so a rotated source Secret is re-read before the credential dies. If the credential is already inside that lead window, `NextRefresh` is the hard expiry so a long probe interval cannot outlive the token. If it is already expired, `NextRefresh` stays unset and the next pass follows the probe interval instead of a 5s rematerialize loop. Opaque long-lived tokens still rematerialize every pass.
- Bind only the ClusterRole in `09-spoke-least-privilege-rbac.yaml` on the spoke. Do not use cluster-admin kubeconfigs. `15-kubeconfig-from-serviceaccount.yaml` builds a kubeconfig for that role's ServiceAccount; its token does not expire, so revoke it by deleting its Secret when the spoke is gone.

## Files

| File | What it shows |
|---|---|
| `00-credential-secret-kubeconfig.yaml` | The input Secret you create by hand for the `kubeconfig` arm, token and client-certificate variants, and the k3d server address tip |
| `01-spokecluster-kubeconfig-minimal.yaml` | Smallest valid SpokeCluster, with the defaults spelled out |
| `02-spokecluster-kubeconfig-full.yaml` | Every optional field set explicitly |
| `03-spokecluster-aws.yaml` | Two EKS spokes through the `aws` provider, one with `identity: podIdentity`, one with `identity: irsa`; the external ID convention and `defaultIdentity` |
| `04-credential-provider-aws-install.yaml` | Helm values for the `aws` provider, with the vela-core and provider install commands, the Pod Identity association and the checks |
| `05-spokecluster-tenant-namespace.yaml` | `detach` outside `vela-system`: no owner reference, owner annotations and labels, the printer columns |
| `06-spokecluster-orphan.yaml` | `deletionPolicy: orphan`, what the kept Secret carries, and how to take it over by hand |
| `07-spokecluster-phase2-stubs.yaml` | `blueprintRef` / `rolloutStrategyRef` accepted and ignored; `infraProvisioning` is denied (see 08) |
| `08-invalid-examples.yaml` | Cases that should be rejected, with where they are refused and the expected error |
| `09-spoke-least-privilege-rbac.yaml` | Spoke-side ClusterRole for the probe and the inventory, bound to a ServiceAccount (kubeconfig spoke) or a Group (provider spoke), plus an optional Deployment-list role |
| `10-networkpolicy.yaml` | Hub NetworkPolicy example for cluster-core (webhook, metrics, egress via cluster-gateway). The chart renders the same policy with `clusterCore.networkPolicy.enabled=true` (off by default); keep this file as a hand-apply reference |
| `11-spokecluster-provider-configfrom.yaml` | Shared provider config in a ConfigMap, merged with `configFrom`, and a role shared by several spokes |
| `12-aws-iam-trust-policies.md` | Hub role trust (Pod Identity, IRSA) and permissions, spoke role trust and permissions, the shared-role variant and the optional `accountRoleArn` chain |
| `13-eks-spoke-authorization.yaml` | The spoke role's Kubernetes identity: `aws-auth` entry or EKS access entry without an access policy, then the Group binding |
| `14-spokecluster-settings-annotations.yaml` | The three provider settings annotations, their defaults and precedence, and a sample of `status.cloud` and `status.clusterInfo` |
| `15-kubeconfig-from-serviceaccount.yaml` | A kubeconfig spoke from a non-expiring ServiceAccount token: build the kubeconfig without printing the token, and revoke it |
| `90-spokecluster-provider-test-k3d.yaml` | A spoke through cluster-gateway's fake test provider. Tests only |
| `99-gateway-secret-reference.yaml` | What the controller produces for each arm, for reading only |
| `spokecluster-create-and-delete.drawio` / `.png` | Diagram of create, probe, inventory and delete for both arms |

## Applying them

The feature gate must be on, or nothing reconciles and status stays empty. The SpokeCluster admission webhook is enabled by default whenever the gate is on (`clusterCore.webhook.enabled=true`); set it to `false` only if you intentionally want CRD-schema-only admission. `clusterCore.replicaCount` defaults to `2` with required hostname pod anti-affinity (and soft zone topology spread) plus a PodDisruptionBudget so the webhook and leader-elected controller survive a node drain. That needs a second node for both pods to become Ready; use `--set clusterCore.replicaCount=1` on single-node sandboxes if you need a lighter footprint:

```
helm install vela-core charts/vela-core -n vela-system --create-namespace \
  --set featureGates.enableClusterInfrastructure=true
```

By default vela-core issues the cluster-gateway serving certificate, as in earlier releases: it fills the Secret `<fullname>-cluster-gateway-tls-v2` at startup and sets the CA on the `v1alpha1.cluster.core.oam.dev` APIService when that APIService points at the chart's cluster-gateway Service (`--cluster-gateway-service`); otherwise it leaves the caBundle unchanged. This works with the chart's default cluster-gateway image. SpokeCluster with a `kubeconfig` credential needs nothing more.

To let cluster-gateway manage its own serving certificate instead, set `multicluster.clusterGateway.manageServingCert=true` (secure TLS on, cert-manager off). The chart then starts cluster-gateway with `--cluster-gateway-tls-secret`, which needs a cluster-gateway build with self-managed serving certificates. The chart's default `multicluster.clusterGateway.image.tag` predates it: set the tag to such a build, or cluster-gateway exits on an unknown flag and vela-core never becomes ready. This setting is independent of `multicluster.clusterGateway.credentialProviders.enabled`.

Things to know about the gateway serving certificate with `manageServingCert=true`. It lives in the same Secret (for the default release name, `kubevela-vela-core-cluster-gateway-tls-v2`):

- **CA changes.** cluster-gateway replaces its CA rarely: within 30 days of the end of its 10-year lifetime, or when the Secret holds no usable CA at the moment the serving certificate must be renewed (a Secret wiped by hand or by a GitOps replace, or one created by a release older than 1.12 whose certificate expires). In the default direct mode (`multicluster.clusterGateway.direct=true`), vela-core reads the CA from the mounted Secret once at start. After a change, calls from vela-core to the gateway fail with `x509: certificate signed by unknown authority` for about one to three minutes (kubelet refreshes the mounted file, then vela-core checks it once a minute). vela-core then logs `The cluster-gateway CA changed, restarting` and the container restarts once, which is why its restart count goes up by one. Through the aggregated API the APIService trusts the old and the new CA during the change, so only direct mode sees the gap.
- **Switching from the default.** With the default, the chart keeps the `caBundle` that vela-core set on the APIService. The first `helm upgrade` with `manageServingCert=true` removes it, and the new gateway pod writes it back as soon as it starts, normally within seconds to tens of seconds. Requests through the aggregated API fail in between; direct mode is not affected.
- **A deleted TLS Secret.** With `manageServingCert=true` the Secret is created empty by the chart, kept on upgrade and uninstall, and filled by cluster-gateway, which cannot create it. If it is deleted, run `helm upgrade` to render it again; a gateway restarted in between exits until it exists. To force a new serving certificate, empty the Secret's `data` instead of deleting it.

For production, prefer cert-manager so the validating webhook can use `failurePolicy: Fail` from the first apply (by default vela-cluster-core generates its own webhook certificate at startup and keeps `Ignore` until its webhook server serves, then sets the CA and policy itself):

```
helm install vela-core charts/vela-core -n vela-system --create-namespace \
  --set featureGates.enableClusterInfrastructure=true \
  --set admissionWebhooks.certManager.enabled=true
```

Note the gate does **not** control whether the CRD exists. Helm applies `crds/` unconditionally, so `kubectl get spokeclusters` works either way; with the gate off the objects simply never get a status.

`clusterCore.networkPolicy.enabled` defaults to `false`. When on, the policy opens the webhook port as to-source (API server IPs vary), restricts `/metrics` to Prometheus, and lets cluster-core egress to DNS, the API server and cluster-gateway. vela-cluster-core calls no cloud API; a credential provider does, and its own chart renders its NetworkPolicy. The policy does not lock cluster-gateway ingress; the aggregated APIService and vela-core also dial it. Turn it on once the egress rules match your environment, or apply `10-networkpolicy.yaml` by hand as a reference.

Tenant-namespace kubeconfig Secrets are read with an uncached API Get. Rotating a source Secret outside the gateway namespace does not fire the gateway-ns Secret informer; the next probe interval rematerializes. Prefer short-lived tokens (a credential provider such as `aws`, or projected ServiceAccount tokens) so a rotate is picked up within one probe. For multi-tenant hubs that should not grant cluster-wide `secrets get`, set `clusterCore.kubeconfigSecretNamespaces` to the tenant namespaces that may hold kubeconfig Secrets (the release namespace already has secrets get via the gateway Role); that drops the ClusterRole `secrets get` and installs Role/RoleBinding gets only in those listed namespaces.

cluster-gateway runs as its own ServiceAccount, `kubevela-cluster-gateway`, whose Role reads Secrets in the release namespace but cannot update them. Only the `clustergateways/health` update subresource writes a Secret, so it is not supported with this chart; KubeVela does not use it, and the chart does not turn on the gateway's `HealthinessCheck` gate.

With the chart defaults (cert-manager off, `admissionWebhooks.patch.enabled=true`), vela-cluster-core runs with `--webhook-tls-secret`: it creates its webhook certificate at startup and sets the caBundle and the failure policy of its own webhook configurations itself, so the webhooks ship `failurePolicy: Ignore` until it serves. With `admissionWebhooks.certManager.enabled=true`, cert-manager supplies the Secret and the caBundle instead; with the patch Job off, you supply them. Prefer `admissionWebhooks.certManager.enabled=true` in production so Fail is present from the first apply. CEL on the CRD and the controller's SpecInvalid re-check remain the backstops during that window.

## CLI

Prefer `vela cluster spokes` over `vela cluster join` for new clusters.

```
vela cluster spokes create my-spoke --kubeconfig ./spoke.kubeconfig
vela cluster spokes create my-spoke --secret my-kubeconfig
vela cluster spokes create prod-east --provider aws \
  --config clusterName=prod-east --config region=us-west-2 \
  --config roleArn=arn:aws:iam::222222222222:role/vela-prod-east \
  --config externalId=us-west-2/111111111111/hub1/vela-system/credential-provider-aws
vela cluster spokes create spoke-c --provider aws \
  --config-from configmap/aws-account-222222222222 --config clusterName=spoke-c
vela cluster spokes list
vela cluster spokes list -A          # every namespace, needs cluster-wide list permission
vela cluster spokes show my-spoke
vela cluster spokes detach my-spoke
```

Every verb works in `vela-system` unless `-n` says otherwise. `list` is the only one that can
span namespaces, with `-A`; it needs cluster-wide list permission on spokeclusters, so a
namespace-scoped caller should use `-n` instead.

`create --kubeconfig` writes a Secret (`<name>-kubeconfig` by default, or the name given with `--secret`) and a `kubeconfig` spoke. `create --secret` alone points at an existing Secret. `create --provider <name>` writes no Secret and makes a `credentialProvider` spoke:

| Flag | Becomes |
|---|---|
| `--config key=value` | A key of the inline `config`, as a string. Repeatable |
| `--config-file <path>` | The inline `config`, from a YAML or JSON object. `--config` keys win over it |
| `--config-from configmap/<name>[:key]` or `secret/<name>[:key]` | A `configFrom` item. Repeatable, kept in order |

`detach` deletes the SpokeCluster; the controller then removes the gateway Secret unless `deletionPolicy` is `orphan`. A kubeconfig source Secret is left in place.

SpokeCluster `metadata.name` must be unique cluster-wide, because the gateway Secret is keyed by that name. Admission does not check which role a provider spoke names. The provider's allowlist is the control: a role that is not on it is refused by the provider. For AWS, an allowlist entry with a `{cluster}` placeholder, for example `arn:aws:iam::222222222222:role/vela-{cluster}`, binds each role to the spoke of that name, and the provider tags the role session with the spoke name so the role's trust policy can require it. Prefer platform-admin creation of provider SpokeClusters over letting tenants pick roles.

## Migrating from `vela cluster join`

`vela cluster join` writes the gateway Secret itself. A SpokeCluster with the same name is refused: the controller will not adopt a Secret it did not create.

To convert a joined cluster:

1. `vela cluster detach <name>` (this drops the join registration)
2. `vela cluster spokes create <name> --kubeconfig ./spoke.kubeconfig`

Or keep the join registration and create a SpokeCluster under a different name. Existing join clusters keep working without any change.

## Migrating from the `aws` arm

Earlier versions had a typed `aws` arm (`type: aws` with `authMode`, `clusterName`, `region`, `roleArn`, `externalId`). It is gone. A SpokeCluster stored with it reads back after the CRD upgrade with the `aws` block pruned and `type: aws` kept. Such an object:

- reports `CredentialValid=False` with reason `SpecInvalid`, and the controller stops touching its gateway Secret. The token in that Secret was minted by the old controller and expires within 15 minutes; nothing renews it.
- can still be deleted on Kubernetes 1.30 or later. The webhook admits an update that leaves `spec` unchanged, and the API server's CRD validation ratcheting lets the unchanged `type: aws` through its enum, so the controller can release its finalizer. On an older API server (or with the `CRDValidationRatcheting` feature gate off) the schema refuses that update whatever the webhook does, and the object stays `Terminating`: move it to the `credentialProvider` arm first (below), or remove the finalizer by hand (`kubectl patch spokecluster <name> --type=merge -p '{"metadata":{"finalizers":null}}'`); vela-cluster-core's gateway-Secret janitor then removes the orphaned gateway Secret within a minute, unless `deletionPolicy` is `orphan`.
- cannot be edited in any other way until its spec is valid again.

Move it to the `credentialProvider` arm, keeping the name, before or right after the upgrade:

```yaml
spec:
  credential:
    type: credentialProvider
    credentialProvider:
      name: aws
      config:                        # the old aws fields, minus authMode
        clusterName: spoke-b
        region: us-west-2
        roleArn: arn:aws:iam::222222222222:role/vela-spoke-b
        externalId: us-west-2/111111111111/hub1/vela-system/credential-provider-aws
```

Apply it over the old object (`kubectl apply`, or `kubectl edit`), or delete the SpokeCluster and create it again. Install the `aws` provider first and bind the AWS identity to the provider's ServiceAccount: the role's trust policy has to trust that identity now, not vela-cluster-core's, and the external ID has to match what the provider's allowlist expects (see `03-spokecluster-aws.yaml`).
