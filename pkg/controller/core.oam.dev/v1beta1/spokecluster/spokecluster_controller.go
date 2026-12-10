/*
Copyright 2026 The KubeVela Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package spokecluster

import (
	"context"
	"errors"
	"fmt"
	"time"

	recorder "github.com/crossplane/crossplane-runtime/v2/pkg/event"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	oamctrl "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
	spokeadmission "github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/spokecluster"
)

const (
	// controllerName names the controller in events and log lines.
	controllerName = "SpokeCluster"

	// defaultProbeInterval and defaultProbeTimeout back up the schema defaults on
	// spec.probeIntervalSeconds and spec.probeTimeoutSeconds. Admission means an admitted
	// object always carries both, so these only ever apply to an object written before the
	// defaults landed, or built directly in a test.
	defaultProbeInterval = 30 * time.Second
	defaultProbeTimeout  = 10 * time.Second

	// minRequeue floors every requeue. A credential whose refresh deadline has already
	// passed would otherwise ask to be reconciled immediately, forever.
	minRequeue = 5 * time.Second

	// probeHeartbeatInterval is how often a healthy spoke may rewrite lastProbeTime
	// (and only that heartbeat) so the LAST PROBE column stays meaningful without
	// an etcd write every probe interval.
	probeHeartbeatInterval = 5 * time.Minute
)

// Condition reasons. These are an operator-facing contract: they are what distinguishes an
// unreachable spoke from a broken credential, so they are stable strings, not prose.
const (
	reasonNoProvider         = "NoProvider"
	reasonSpecInvalid        = "SpecInvalid"
	reasonMaterializeFailed  = "MaterializeFailed"
	reasonMaterialized       = "Materialized"
	reasonRegisterFailed     = "RegisterFailed"
	reasonSecretMaterialized = "SecretMaterialized"
	reasonProbeFailed        = "ProbeFailed"
	reasonProbeSucceeded     = "ProbeSucceeded"
	reasonDiscoveryFailed    = "DiscoveryFailed"
	reasonDiscoveryOK        = "DiscoveryOK"

	// A provider spoke's credential is resolved by cluster-gateway, not here, so
	// CredentialValid is reported from the probe: ProviderResolved when a request went
	// through, ProviderPending until the first probe has an answer.
	reasonProviderResolved = "ProviderResolved"
	reasonProviderPending  = "ProviderPending"
)

// Reasons cluster-gateway gives when it cannot get a credential for a provider spoke. It
// returns one of them as details.causes[].reason on the proxied response, and the probe
// copies it onto CredentialValid=False. The strings are a contract with cluster-gateway.
const (
	reasonFeatureDisabled       = "FeatureDisabled"
	reasonProviderNotRegistered = "ProviderNotRegistered"
	reasonProviderIncompatible  = "ProviderIncompatible"
	reasonProviderUnavailable   = "ProviderUnavailable"
	reasonAccessDenied          = "AccessDenied"
	reasonConfigInvalid         = "ConfigInvalid"
)

// reasonConfigRefNotFound reports a credentialProvider config source that cannot be read.
const reasonConfigRefNotFound = "ConfigRefNotFound"

// reasonCAMismatch is the cause cluster-gateway names when the spoke's serving certificate
// does not verify against the CA the provider returned. It goes on Connected, not on
// CredentialValid: the credential was resolved, the spoke's identity was not.
const reasonCAMismatch = "CAMismatch"

// Reconcile brings one SpokeCluster's status in line with the spoke's live state.
//
// The order is fixed: fetch, deletion dispatch, finalizer, then connect. The finalizer is
// persisted before any external side effect, so a spoke that got as far as a gateway Secret
// always has teardown guaranteed. Adding it does trigger a follow-up reconcile, but this
// pass carries on into the connect sequence rather than returning early, so a first-time
// SpokeCluster reaches Connected in one pass instead of two.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	klog.InfoS("Reconcile SpokeCluster", "spokecluster", klog.KRef(req.Namespace, req.Name))

	sc := &v1beta1.SpokeCluster{}
	if err := r.Get(ctx, req.NamespacedName, sc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !sc.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, sc)
	}

	if !controllerutil.ContainsFinalizer(sc, FinalizerName) {
		controllerutil.AddFinalizer(sc, FinalizerName)
		if err := r.Update(ctx, sc); err != nil {
			return ctrl.Result{}, err
		}
	}

	return r.reconcileConnect(ctx, sc)
}

// reconcileConnect runs the connect sequence and writes status exactly once, whichever step
// it got to. It stops at the first hard failure: no registration after a credential
// failure, no probe after a failed registration, no discovery after a failed probe, so the
// conditions read as a prefix of the sequence rather than a mix of stale and fresh.
//
// The status copy starts from the object's current status, which is what lets a discovery
// failure keep the last known good clusterInfo instead of blanking it.
func (r *Reconciler) reconcileConnect(ctx context.Context, sc *v1beta1.SpokeCluster) (ctrl.Result, error) {
	status := sc.Status.DeepCopy()
	forgetClusterIDOnSpecChange(sc, status)
	r.forgetCloudOnSpecChange(sc, status)
	status.ObservedGeneration = sc.Generation

	// Re-check Phase 1 admission rules even when the validating webhook is Ignore
	// (bootstrap window before vela-cluster-core serves it) or disabled. A stored provision/adopt/local/azure
	// object must not register a gateway Secret.
	if errs := spokeadmission.Validate(sc); len(errs) > 0 {
		msg := errs.ToAggregate().Error()
		setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonSpecInvalid, msg)
		markConnectionUnobserved(status, reasonSpecInvalid, msg)
		return r.finish(ctx, sc, status, probeInterval(sc), nil)
	}

	// Every failure before the probe reports Unknown rather than Disconnected: the spoke was
	// never reached, so its reachability is genuinely unobserved this pass. Disconnected
	// would claim we looked and found it down, and leaving a previous Connected in place
	// would keep asserting reachability the controller can no longer see.
	//
	// The Connected *condition* must move to Unknown as well. status.connection alone left
	// kubectl describe showing Connected=True "spoke answered the authenticated probe" after a
	// credential or registration failure.
	//
	// A credentialProvider spoke has nothing to materialize: the gateway Secret names the
	// provider and cluster-gateway resolves the credential on request.
	if sc.Spec.Credential.Type == v1beta1.CredentialTypeCredentialProvider {
		ref, err := credential.ProviderRefFor(sc.Spec.Credential)
		if err != nil {
			// Validate above already refuses everything ProviderRefFor does, so this is
			// a backstop that keeps a malformed config from being written to the Secret.
			setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonSpecInvalid, err.Error())
			markConnectionUnobserved(status, reasonSpecInvalid, err.Error())
			return r.finish(ctx, sc, status, probeInterval(sc), nil)
		}
		if len(sc.Spec.Credential.CredentialProvider.ConfigFrom) > 0 {
			// Nothing is written until the whole config can be built; an existing provider
			// gateway Secret keeps its last config. A missing object or key waits for the
			// ConfigMap or Secret watch or the next pass; a failed read or a bad value is
			// retried with backoff.
			if ref.Config, err = credential.MergedConfig(ctx, r.secretReader(), sc); err != nil {
				// A value that is not an object is ConfigInvalid; a missing or unreadable
				// source is ConfigRefNotFound.
				reason := reasonConfigRefNotFound
				var invalid *credential.ConfigValueError
				if errors.As(err, &invalid) {
					reason = reasonConfigInvalid
				}
				setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reason, err.Error())
				markConnectionUnobserved(status, reason, err.Error())
				var notFound *credential.ConfigRefNotFoundError
				if errors.As(err, &notFound) {
					err = nil
				}
				if holdErr := r.holdGatewaySecret(ctx, sc, status, reason); holdErr != nil {
					return r.finish(ctx, sc, status, 0, holdErr)
				}
				return r.finish(ctx, sc, status, probeInterval(sc), err)
			}
		}
		return r.reconcileProviderConnect(ctx, sc, status, ref)
	}

	// Only a provider spoke has a cloud status; a spoke switched to a kubeconfig drops it.
	status.Cloud = nil

	registryKey := sc.Spec.Credential.Type
	provider, err := r.Providers.For(registryKey)
	if err != nil {
		setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonNoProvider, err.Error())
		markConnectionUnobserved(status, reasonNoProvider, err.Error())
		return r.finish(ctx, sc, status, 0, err)
	}

	// A credential still well short of its refresh deadline is reused rather than
	// re-derived. Only the kubeconfig path reaches this point, so a Materialize is a read
	// of the source Secret, a parse of the kubeconfig and a DNS check of its endpoint.
	// Reusing the result spares that work on every probe interval for a credential whose
	// expiry is known (a JWT with exp, or a client certificate) and whose source Secret is
	// watched, so a change to it is seen at once anyway.
	//
	// The margin is one probe interval, so anything served here stays valid past the next
	// scheduled pass rather than merely valid now; see nextRequeue and the probe-failure
	// exit below, which requeues without consulting the refresh deadline. A provider that
	// reports no deadline is never cached at all: see credentialCache.Put.
	materialized, cached := r.credentials.Get(sc, probeInterval(sc))
	if !cached {
		// Read before Materialize: a source-Secret event that lands while it runs
		// invalidates the spoke, and the credential read before that event is not stored.
		epoch := r.credentials.Epoch(client.ObjectKeyFromObject(sc))
		materialized, err = provider.Materialize(ctx, r.secretReader(), sc)
		// Counted here and not on the cache-hit path: the counter measures real provider
		// work (a read and parse of the source kubeconfig Secret), not reconcile passes.
		observeCredentialRefresh(sc, err)
		if err != nil {
			r.credentials.Invalidate(client.ObjectKeyFromObject(sc))
			delErr := r.deleteGatewaySecret(ctx, sc)
			msg := err.Error()
			setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonMaterializeFailed, msg)
			setCondition(status, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reasonMaterializeFailed,
				revokeMessage("materialize failure", delErr))
			markConnectionUnobserved(status, reasonMaterializeFailed, msg)
			if delErr != nil {
				return r.finish(ctx, sc, status, 0, fmt.Errorf("materialize failed (%w); also failed revoking gateway Secret: %w", err, delErr))
			}
			return r.finish(ctx, sc, status, 0, err)
		}
		r.credentials.PutIfCurrent(sc, materialized, epoch)
	} else if err := revalidateSpokeTargets(materialized); err != nil {
		// Deliberately not counted as a credential refresh: this is a cache hit that failed
		// revalidation, so no provider work happened and calling it a refresh would inflate
		// the counter that exists to measure exactly that. The failure is already reported
		// through vela_cluster_condition_failures_total on CredentialValid.
		// SSRF-02: DNS can rebind after the point-in-time check inside Materialize.
		// Re-resolve on every reconcile (including cache hits) and revoke the gateway
		// Secret so cluster-gateway stops dialing a newly blocked address. cluster-gateway
		// has no dial-time denylist and cannot pin ServerName separately from the
		// endpoint host, so this reconcile-time revoke is the available control point.
		r.credentials.Invalidate(client.ObjectKeyFromObject(sc))
		delErr := r.deleteGatewaySecret(ctx, sc)
		msg := "spoke endpoint or proxy-url failed revalidation (possible DNS rebinding): " + err.Error()
		setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonMaterializeFailed, msg)
		setCondition(status, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reasonMaterializeFailed,
			revokeMessage("endpoint revalidation failure", delErr))
		markConnectionUnobserved(status, reasonMaterializeFailed, msg)
		if delErr != nil {
			return r.finish(ctx, sc, status, probeInterval(sc),
				fmt.Errorf("endpoint revalidation failed (%w); also failed revoking gateway Secret: %w", err, delErr))
		}
		return r.finish(ctx, sc, status, probeInterval(sc), nil)
	}
	setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonMaterialized,
		"credential materialized for endpoint "+materialized.Endpoint)

	outcome, err := r.register(ctx, sc, materialized)
	if err != nil {
		return r.finishRegisterFailed(ctx, sc, status, err)
	}
	r.markRegistered(sc, status, outcome)

	latency, probeErr := r.probeSpoke(ctx, sc)
	probedAt := metav1.Now()
	status.LastProbeTime = &probedAt
	if probeErr != nil {
		// The raw error names the hub's own cluster-gateway proxy URL, never the spoke, so
		// reporting it verbatim sends operators to the wrong address. describeProbeFailure
		// puts the unreachable endpoint and the timeout that applied into the message.
		setCondition(status, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonProbeFailed,
			describeProbeFailure(sc, materialized.Endpoint, probeErr))
		status.Connection = v1beta1.ConnectionStateDisconnected
		klog.InfoS("Spoke probe failed", "spokecluster", klog.KObj(sc), "endpoint", materialized.Endpoint,
			"timeout", probeTimeout(sc), "err", probeErr)
		// A 401 is the only probe outcome carrying credential information: the spoke read
		// the token and rejected it. Drop the cached copy so the next pass re-reads the
		// source Secret rather than serving the same rejected credential until its refresh
		// deadline, which an out-of-band revocation (ServiceAccount or token deleted on
		// the spoke, certificate revoked) would otherwise stretch to the full reuse window.
		//
		// Deliberately not any other failure. A 403 means the token authenticated and RBAC
		// refused it, so re-reading cannot help. A timeout, a gateway 5xx, a refused
		// connection or a TLS error never tested the credential at all, so there is
		// nothing to learn from reading it again.
		//
		// A permanently rejected credential is therefore re-read once per probe interval,
		// which is what this controller did on every pass before the cache existed.
		if apierrors.IsUnauthorized(probeErr) {
			r.credentials.Invalidate(client.ObjectKeyFromObject(sc))
		}
		// Deliberately no error: an unreachable spoke is state to report, not a controller
		// fault to back off on. The plain probe interval also skips the refresh cap, so a
		// disconnected spoke with an expiring credential can idle up to one interval past
		// expiry; harmless, because the next pass re-reads the source before probing.
		return r.finish(ctx, sc, status, probeInterval(sc), nil)
	}
	// The measured latency belongs in clusterInfo.latencyMillis, not in this message: a
	// message that changes every pass would make every status write a real write for no
	// added information, and it is already reported in a field with a printer column.
	setCondition(status, v1beta1.SpokeClusterConditionConnected, metav1.ConditionTrue, reasonProbeSucceeded,
		"spoke answered the authenticated probe")
	status.Connection = v1beta1.ConnectionStateConnected
	// Successful probes only: a failed probe's duration is a timeout, and mixing timeouts
	// into the same histogram makes a quantile meaningless.
	observeProbeLatency(sc, latency)

	r.syncInventory(ctx, sc, status, materialized, latency)

	return r.finish(ctx, sc, status, nextRequeue(sc, materialized), nil)
}

// reconcileProviderConnect is the connect sequence for a provider spoke: register, probe,
// discover. It has no credential step. Nothing is materialized, nothing is cached and
// nothing is refreshed here, because the credential never reaches this process:
// cluster-gateway asks the provider for it when it proxies a request.
//
// CredentialValid is therefore an observation made through the probe rather than a fact
// established before it:
//
//   - the probe went through: True, ProviderResolved.
//   - cluster-gateway refused to proxy and named a cause: False, with that cause as the
//     reason (one of the six provider reasons) and the provider's message.
//   - the probe failed for any other reason, CAMismatch included (reported on Connected):
//     the credential was not what failed, or nothing says so. A previous True is left
//     alone; a previous provider failure is not kept, because it describes a refusal that
//     did not just happen.
func (r *Reconciler) reconcileProviderConnect(ctx context.Context, sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, ref *credential.ProviderRef) (ctrl.Result, error) {
	// A spoke that was a kubeconfig spoke a moment ago may still have a credential cached
	// under the same key. It must not outlive the switch.
	r.credentials.Invalidate(client.ObjectKeyFromObject(sc))

	// Before registration, so a failed registration does not leave a condition from the
	// previous credential type in place.
	pending := fmt.Sprintf("provider %q resolves the credential when cluster-gateway proxies a request; waiting for the first probe", ref.Name)
	current := meta.FindStatusCondition(status.Conditions, v1beta1.SpokeClusterConditionCredentialValid)
	if current == nil || !isProviderCredentialReason(current.Reason) {
		// Nothing yet, or a condition left by another credential type (Materialized,
		// MaterializeFailed, SpecInvalid): neither says anything about this provider.
		setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionUnknown, reasonProviderPending, pending)
	}

	outcome, err := r.registerProvider(ctx, sc, ref)
	if err != nil {
		return r.finishRegisterFailed(ctx, sc, status, err)
	}
	r.markRegistered(sc, status, outcome)

	endpointHint := fmt.Sprintf("the endpoint provider %q resolves", ref.Name)
	latency, probeErr := r.probeSpoke(ctx, sc)
	probedAt := metav1.Now()
	status.LastProbeTime = &probedAt
	if probeErr != nil {
		status.Connection = v1beta1.ConnectionStateDisconnected
		reason, message, ok := providerFailureCause(probeErr)
		if ok && reason != reasonCAMismatch {
			// Not describeProbeFailure: it would read the 503 or 403 that carries the cause
			// as an unreachable spoke or as missing RBAC on the spoke, and neither is true.
			// The request never left cluster-gateway.
			setCondition(status, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonProbeFailed,
				fmt.Sprintf("spoke %q was not probed: cluster-gateway could not get a credential from provider %q (%s): %s",
					sc.Name, ref.Name, reason, message))
			setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reason,
				fmt.Sprintf("provider %q: %s", ref.Name, message))
			klog.InfoS("Provider could not resolve a credential for the spoke", "spokecluster", klog.KObj(sc),
				"provider", ref.Name, "reason", reason, "message", message)
		} else {
			if ok {
				setCondition(status, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonCAMismatch,
					fmt.Sprintf("spoke %q: its serving certificate does not verify against the CA provider %q returned: %s",
						sc.Name, ref.Name, message))
			} else {
				setCondition(status, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonProbeFailed,
					describeProbeFailure(sc, endpointHint, probeErr))
			}
			if cond := meta.FindStatusCondition(status.Conditions, v1beta1.SpokeClusterConditionCredentialValid); cond != nil && cond.Status == metav1.ConditionFalse {
				setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionUnknown, reasonProviderPending,
					fmt.Sprintf("provider %q: the last probe failed without a credential cause; see the Connected condition", ref.Name))
			}
			klog.InfoS("Spoke probe failed", "spokecluster", klog.KObj(sc), "provider", ref.Name,
				"timeout", probeTimeout(sc), "err", probeErr)
		}
		r.syncCloud(ctx, sc, status, false)
		// No error, for the reason given on the kubeconfig path: an unreachable spoke, or
		// a provider that refuses, is state to report and not a controller fault.
		return r.finish(ctx, sc, status, probeInterval(sc), nil)
	}
	setCondition(status, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonProviderResolved,
		fmt.Sprintf("provider %q resolved a credential that the spoke accepted", ref.Name))
	setCondition(status, v1beta1.SpokeClusterConditionConnected, metav1.ConditionTrue, reasonProbeSucceeded,
		"spoke answered the authenticated probe")
	status.Connection = v1beta1.ConnectionStateConnected
	observeProbeLatency(sc, latency)

	// nil Materialized: the endpoint is not known in this process. discover takes it from
	// the ClusterGateway object instead. The cloud status is copied in the same pass as
	// the inventory (Requirement 15.15), so inventoryDue is asked before the pass runs.
	inventoryPass := r.inventoryDue(sc, status)
	r.syncInventory(ctx, sc, status, nil, latency)
	r.syncCloud(ctx, sc, status, inventoryPass)

	return r.finish(ctx, sc, status, probeInterval(sc), nil)
}

// revokeMessage is the Registered message after a credential failure revoked, or tried to
// revoke, the gateway Secret. A failed delete must not read as revoked: cluster-gateway may
// still serve the old Secret.
func revokeMessage(cause string, delErr error) string {
	if delErr != nil {
		return fmt.Sprintf("failed to revoke the gateway secret after %s, cluster-gateway may still serve it: %v", cause, delErr)
	}
	return "gateway secret revoked after " + cause
}

// holdGatewaySecret decides what happens to the gateway Secret while a provider spoke's
// config cannot be built. A provider Secret keeps its last good config. Any other Secret
// this SpokeCluster owns was written by the kubeconfig arm and still holds that
// credential, so it is deleted: an arm switch with a mistyped reference must not leave a
// token on the hub that cluster-gateway keeps serving.
//
// reason is the CredentialValid reason of the config failure; the Registered condition
// carries it too.
func (r *Reconciler) holdGatewaySecret(ctx context.Context, sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, reason string) error {
	secret := &corev1.Secret{}
	err := r.Get(ctx, gatewaySecretKey(sc), secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to read gateway secret %s: %w", gatewaySecretKey(sc), err)
	}
	if err == nil {
		if adoptErr := verifyAdoptable(sc, secret); adoptErr != nil {
			setCondition(status, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reason,
				fmt.Sprintf("configFrom cannot be resolved; gateway secret %s/%s is not managed by this SpokeCluster and is left in place: %v",
					secret.Namespace, secret.Name, adoptErr))
			return nil
		}
		if secret.Labels[clustercommon.LabelKeyClusterCredentialType] == credential.GatewayCredentialTypeProvider {
			setCondition(status, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionTrue, reasonSecretMaterialized,
				fmt.Sprintf("gateway secret keeps the last config that could be built, for provider %q; configFrom cannot be resolved",
					secret.Data[credential.GatewaySecretKeyProvider]))
			return nil
		}
	}
	if err := r.deleteGatewaySecret(ctx, sc); err != nil {
		return fmt.Errorf("failed to revoke the gateway secret of the previous credential: %w", err)
	}
	setCondition(status, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reason,
		"no gateway secret until configFrom can be resolved")
	return nil
}

// isProviderCredentialReason reports whether a CredentialValid reason was set by the
// provider path, as opposed to left behind by the kubeconfig path or by validation.
func isProviderCredentialReason(reason string) bool {
	switch reason {
	case reasonProviderResolved, reasonProviderPending:
		return true
	}
	return isProviderFailureReason(reason)
}

// finishRegisterFailed ends a pass whose gateway Secret write failed.
func (r *Reconciler) finishRegisterFailed(ctx context.Context, sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, err error) (ctrl.Result, error) {
	setCondition(status, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reasonRegisterFailed, err.Error())
	markConnectionUnobserved(status, reasonRegisterFailed, err.Error())
	return r.finish(ctx, sc, status, 0, err)
}

// markRegistered records a successful gateway Secret write. The event is emitted from the
// pass that did the write rather than from finish: it is about the Secret, not about a
// status transition, and it has no condition to compare.
func (r *Reconciler) markRegistered(sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, outcome registerOutcome) {
	r.emitGatewaySecretEvent(sc, outcome)
	setCondition(status, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionTrue, reasonSecretMaterialized,
		"gateway secret is up to date")
}

// probeSpoke dispatches to the probe seam when a test set one, and to the real probe
// otherwise.
func (r *Reconciler) probeSpoke(ctx context.Context, sc *v1beta1.SpokeCluster) (time.Duration, error) {
	if r.probeFn != nil {
		return r.probeFn(ctx, sc)
	}
	return r.probe(ctx, sc)
}

// discoverSpoke dispatches to the discovery seam when a test set one, and to the real
// discovery otherwise.
func (r *Reconciler) discoverSpoke(ctx context.Context, sc *v1beta1.SpokeCluster, m *credential.Materialized, latency time.Duration) (*v1beta1.SpokeClusterInfo, error) {
	if r.discoverFn != nil {
		return r.discoverFn(ctx, sc, m, latency)
	}
	return r.discover(ctx, sc, m, latency)
}

// finish ends every pass the same way: write the status that was computed, then either
// surface the failure for controller-runtime's exponential backoff or schedule the next
// pass. Status is written first so a failure is still visible to an operator even though
// the pass errors out.
func (r *Reconciler) finish(ctx context.Context, sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, requeue time.Duration, reconcileErr error) (ctrl.Result, error) {
	prev := sc.Status
	// Outside the write guard on purpose. A healthy spoke's status write is suppressed as
	// a no-op, and a scrape must still see the current connection state. finish is also
	// the one place every exit converges on, including the pre-probe failures that report
	// Unknown, which the gauge reads as 0.
	observeConnection(sc, status)
	if statusNeedsWrite(prev, *status) {
		if err := r.updateStatus(ctx, sc, status); err != nil {
			return ctrl.Result{}, err
		}
		// Events and counters describe the status that was actually persisted. Emitting
		// first would fire ProbeSucceeded (and increment the transition counter) on a
		// conflict that then retries, so the next successful write looks like a no-op.
		r.emitStatusEvents(sc, &prev, status)
	}
	if reconcileErr != nil {
		return ctrl.Result{}, reconcileErr
	}
	if requeue < minRequeue {
		requeue = minRequeue
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

// updateStatus replaces status wholesale through the status subresource, retrying on
// conflict. Replacing rather than merging is safe because this controller is the only
// writer of SpokeCluster status: the hub pulls spoke state, the spoke pushes nothing.
func (r *Reconciler) updateStatus(ctx context.Context, sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus) error {
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		latest := &v1beta1.SpokeCluster{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(sc), latest); err != nil {
			return err
		}
		latest.Status = *status
		return r.Status().Update(ctx, latest)
	})
}

// statusNeedsWrite reports whether next differs from prev in any operator-facing
// field. latencyMillis still moves on every healthy pass and is stripped from the
// compare so it does not force a write alone. lastSyncedTime moves once per
// inventory interval and is written, because it is what spaces inventory reads. lastProbeTime
// is written on the first probe and then at most once per probeHeartbeatInterval
// while Connected stays True, so LAST PROBE stays recent without ~2 etcd writes
// per spoke per interval. Connection flips always write. Repeated probe failures
// (Connected=False, ProbeFailed) also write whenever lastProbeTime advances, so
// a stuck outage keeps LAST PROBE moving even when the error text is unchanged.
func statusNeedsWrite(prev, next v1beta1.SpokeClusterStatus) bool {
	if !apiequality.Semantic.DeepEqual(statusForCompare(prev), statusForCompare(next)) {
		return true
	}
	if probeFailedLastProbeAdvanced(prev, next) {
		return true
	}
	return lastProbeNeedsWrite(prev.LastProbeTime, next.LastProbeTime)
}

func probeFailedLastProbeAdvanced(prev, next v1beta1.SpokeClusterStatus) bool {
	cond := meta.FindStatusCondition(next.Conditions, v1beta1.SpokeClusterConditionConnected)
	if cond == nil || cond.Status != metav1.ConditionFalse || (cond.Reason != reasonProbeFailed && cond.Reason != reasonCAMismatch) {
		return false
	}
	if next.LastProbeTime == nil {
		return false
	}
	if prev.LastProbeTime == nil {
		return true
	}
	return !next.LastProbeTime.Equal(prev.LastProbeTime)
}

func statusForCompare(in v1beta1.SpokeClusterStatus) *v1beta1.SpokeClusterStatus {
	out := in.DeepCopy()
	out.LastProbeTime = nil
	if out.ClusterInfo != nil {
		out.ClusterInfo.LatencyMillis = 0
	}
	return out
}

func lastProbeNeedsWrite(prev, next *metav1.Time) bool {
	if next == nil {
		return false
	}
	if prev == nil {
		return true
	}
	return next.Time.Sub(prev.Time) >= probeHeartbeatInterval
}

// setCondition records one condition. meta.SetStatusCondition leaves LastTransitionTime
// alone when the status has not flipped, so a steadily connected spoke does not churn its
// conditions on every pass.
func setCondition(status *v1beta1.SpokeClusterStatus, condType string, condStatus metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type:    condType,
		Status:  condStatus,
		Reason:  reason,
		Message: message,
	})
}

// markConnectionUnobserved sets status.connection and the Connected condition to Unknown
// when this pass never reached the probe. reason and message name the earlier failure so
// describe stays accurate after a previously Connected spoke loses its credential.
func markConnectionUnobserved(status *v1beta1.SpokeClusterStatus, reason, message string) {
	status.Connection = v1beta1.ConnectionStateUnknown
	setCondition(status, v1beta1.SpokeClusterConditionConnected, metav1.ConditionUnknown, reason, message)
}

// probeInterval is how often a spoke is probed when nothing else forces an earlier pass.
func probeInterval(sc *v1beta1.SpokeCluster) time.Duration {
	if sc.Spec.ProbeIntervalSeconds > 0 {
		return time.Duration(sc.Spec.ProbeIntervalSeconds) * time.Second
	}
	return defaultProbeInterval
}

// nextRequeue is the probe interval, capped by the credential's own refresh deadline. That
// cap is what gets a kubeconfig whose credential has a known expiry (a JWT with exp, or a
// client certificate) re-read before that expiry, rather than on whatever cadence someone
// chose for probing. An opaque token reports a zero NextRefresh and so just follows the
// probe interval, as does a provider spoke, whose credential never reaches this process.
//
// The result can be zero or negative when the deadline has already passed; finish applies
// the floor.
func nextRequeue(sc *v1beta1.SpokeCluster, m *credential.Materialized) time.Duration {
	requeue := probeInterval(sc)
	if m == nil || m.NextRefresh.IsZero() {
		return requeue
	}
	if untilRefresh := time.Until(m.NextRefresh); untilRefresh < requeue {
		return untilRefresh
	}
	return requeue
}

// ignoreOwnStatusWrites keeps the controller from reacting to the status it just wrote.
//
// Every pass records a fresh lastProbeTime and a freshly measured latency, so every pass
// changes status, and each of those changes comes back as an update event that triggers
// another pass. Left unfiltered that multiplied the work: a single spoke on a 10 second
// probe interval reconciled about 26 times a minute instead of 6, probing the spoke every
// time, and the amplification scales with the fleet.
//
// The filter is written out rather than using predicate.GenerationChangedPredicate because
// generation does not move when a finalizer is added or when a deletion timestamp is set,
// and dropping the deletion event would leave teardown waiting on the next requeue instead
// of starting immediately. A change to the provider spoke setting annotations
// (credential.SettingAnnotations) also passes: it moves no generation, and the controller
// copies those annotations to the gateway Secret. Cadence stays with RequeueAfter, which is where this controller
// wants it: status tracks live state on the probe interval, not on how often status changes.
var ignoreOwnStatusWrites = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		if e.ObjectOld == nil || e.ObjectNew == nil {
			return true
		}
		if e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() {
			return true
		}
		// The provider spoke settings are annotations, so a change to them moves no
		// generation. They are copied to the gateway Secret, which needs a pass.
		if credential.SettingAnnotationsChanged(e.ObjectOld.GetAnnotations(), e.ObjectNew.GetAnnotations()) {
			return true
		}
		// Compare whether the object is deleting, not the timestamp pointers: old and new
		// are distinct objects, so their pointers never match and comparing them directly
		// would let every update through once deletion had started.
		return (e.ObjectOld.GetDeletionTimestamp() != nil) != (e.ObjectNew.GetDeletionTimestamp() != nil)
	},
}

// SetupWithManager registers the reconciler with the manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.record = recorder.NewAPIRecorder(mgr.GetEventRecorderFor(controllerName)).
		WithAnnotations("controller", controllerName)
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1beta1.SpokeCluster{}, configMapRefIndex, configMapRefIndexKeys); err != nil {
		return fmt.Errorf("unable to index SpokeClusters by configFrom ConfigMap: %w", err)
	}
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1beta1.SpokeCluster{}, configSecretRefIndex, configSecretRefIndexKeys); err != nil {
		return fmt.Errorf("unable to index SpokeClusters by configFrom Secret: %w", err)
	}
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: r.concurrentReconciles,
		}).
		For(&v1beta1.SpokeCluster{}, builder.WithPredicates(ignoreOwnStatusWrites)).
		// Source kubeconfig Secrets and configFrom Secrets in the gateway namespace
		// already sit in the RBAC-01 informer. A cluster-wide Secret watch would need
		// ClusterRole list/watch, which that change removed on purpose. Tenant-namespace
		// changes still wait for the next probe (APIReader re-reads them).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.mapSourceSecret),
			builder.WithPredicates(sourceKubeconfigSecretPredicate)).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(r.mapConfigMap), builder.OnlyMetadata).
		Complete(r)
}

// Setup adds the SpokeCluster controller to the manager, unless the feature gate is off, in
// which case nothing is registered and the CRD stays inert.
//
// This runs in the separate vela-cluster-core manager (cmd/cluster-core), never in
// vela-core; see the note on pkg/controller/core.oam.dev/v1beta1.Setup.
// credentialCacheTTL and inventoryInterval are passed separately from args rather than added
// to oamctrl.Args, which is shared with the vela-core controllers that have neither.
func Setup(mgr ctrl.Manager, args oamctrl.Args, credentialCacheTTL, inventoryInterval time.Duration) error {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableClusterInfrastructure) {
		klog.InfoS("SpokeCluster controller disabled because its feature gate is off",
			"gate", features.EnableClusterInfrastructure)
		return nil
	}
	// The TTL is a ceiling, never an extension: an entry is served until the earlier of it
	// and the credential's own refresh deadline, so no value can make a credential outlive
	// its expiry. What a larger value gives up is the backstop: the TTL bounds how long a
	// missed source-Secret event can leave a rotated kubeconfig unread, and a client
	// certificate valid for a year has no nearer deadline of its own.
	switch {
	case credentialCacheTTL <= 0:
		klog.InfoS("Spoke credential caching is disabled; every reconcile will re-read and parse the "+
			"source kubeconfig Secret of each kubeconfig spoke",
			"credentialCacheTTL", credentialCacheTTL)
	case credentialCacheTTL > DefaultCredentialCacheTTL:
		// Allowed, and it takes effect for a credential with a distant expiry such as a
		// long-lived client certificate. Logged because it lengthens the window described
		// above.
		klog.InfoS("Spoke credential cache TTL is above the default; a kubeconfig credential with a distant "+
			"expiry may be reused for this long if a change to its source Secret is ever missed",
			"credentialCacheTTL", credentialCacheTTL, "default", DefaultCredentialCacheTTL)
	default:
		klog.V(1).InfoS("Spoke credential cache enabled", "credentialCacheTTL", credentialCacheTTL)
	}

	// Uncached and multicluster-aware, for the reason spelled out on Reconciler.SpokeReader.
	spokeReader, err := pkgmulticluster.NewDefaultClient(mgr.GetConfig(), client.Options{Scheme: mgr.GetScheme()})
	if err != nil {
		return fmt.Errorf("unable to build the multicluster client for spoke discovery: %w", err)
	}
	r := &Reconciler{
		Client:               mgr.GetClient(),
		SpokeReader:          spokeReader,
		SecretReader:         mgr.GetAPIReader(),
		Scheme:               mgr.GetScheme(),
		Config:               mgr.GetConfig(),
		Providers:            credential.DefaultRegistry(),
		concurrentReconciles: args.ConcurrentReconciles,
		inventoryInterval:    inventoryInterval,
		// Background rather than a manager context: the cache's sweeper goroutine should
		// live exactly as long as the process, and Setup runs before the manager exposes
		// a context of its own. A non-positive TTL yields a nil cache, which disables
		// caching and restores per-pass materialization.
		credentials: newCredentialCache(context.Background(), credentialCacheTTL),
	}
	if err := mgr.Add(manager.RunnableFunc(r.StartGatewaySecretJanitor)); err != nil {
		return fmt.Errorf("unable to add gateway secret janitor: %w", err)
	}
	return r.SetupWithManager(mgr)
}

// revalidateSpokeTargets re-runs the endpoint policy for a cached credential on
// every pass: the endpoint, and the proxy-url that cluster-gateway dials first
// when one is set.
func revalidateSpokeTargets(m *credential.Materialized) error {
	if err := credential.ValidateSpokeEndpoint(m.Endpoint); err != nil {
		return err
	}
	return credential.ValidateSpokeProxyURL(m.ProxyURL)
}
