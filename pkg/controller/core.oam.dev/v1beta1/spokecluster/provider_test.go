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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

const (
	testProviderConfig     = `{"clusterName":"atmos-spoke-b","region":"us-west-2","roleArn":"arn:aws:iam::222222222222:role/vela-spoke-b","externalId":"ext"}`
	testProviderConfigJSON = `{"clusterName":"atmos-spoke-b","externalId":"ext","region":"us-west-2","roleArn":"arn:aws:iam::222222222222:role/vela-spoke-b"}`
)

// providerSpoke is connectableSpoke with a generic provider credential.
func providerSpoke(name string) *v1beta1.SpokeCluster {
	sc := connectableSpoke(name)
	sc.Spec.Credential = v1beta1.CredentialSpec{
		Type: v1beta1.CredentialTypeCredentialProvider,
		CredentialProvider: &v1beta1.CredentialProviderCredential{
			Name:   "aws",
			Config: &runtime.RawExtension{Raw: []byte(testProviderConfig)},
		},
	}
	return sc
}

// providerReconciler wires a provider spoke with a probe that returns probeErr. Its
// registry fails the test when asked for anything: a provider spoke must never reach
// Providers.For or Materialize.
func providerReconciler(t GinkgoTInterface, sc *v1beta1.SpokeCluster, probeErr error, objs ...client.Object) *Reconciler {
	t.Helper()
	r := newTestReconciler(t, append([]client.Object{sc}, objs...)...)
	reg, provider := kubeconfigRegistryWithProvider(nil, errors.New("a provider spoke must not be materialized"))
	delete(reg, v1beta1.CredentialTypeKubeconfig)
	reg[v1beta1.CredentialTypeCredentialProvider] = provider
	r.Providers = reg
	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) {
		return 7 * time.Millisecond, probeErr
	}
	r.discoverFn = func(_ context.Context, _ *v1beta1.SpokeCluster, m *credential.Materialized, latency time.Duration) (*v1beta1.SpokeClusterInfo, error) {
		if m != nil {
			t.Errorf("a provider spoke must be discovered with no Materialized, got %+v", m)
		}
		return &v1beta1.SpokeClusterInfo{KubernetesVersion: "v1.31.5", LatencyMillis: latency.Milliseconds()}, nil
	}
	return r
}

// gatewayCause is the error the probe gets when cluster-gateway cannot resolve a
// credential: a Status whose details carry the cause.
func gatewayCause(code int32, reason, message string) error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{
		Status:  metav1.StatusFailure,
		Code:    code,
		Reason:  metav1.StatusReasonServiceUnavailable,
		Message: "cluster-gateway could not get a credential for the cluster",
		Details: &metav1.StatusDetails{
			Causes: []metav1.StatusCause{{Type: metav1.CauseType(reason), Message: message}},
		},
	}}
}

func wantProviderSecret(t GinkgoTInterface, secret *corev1.Secret) {
	t.Helper()
	if got := secret.Labels[credentialTypeLabel]; got != "Provider" {
		t.Errorf("credential-type label = %q, want Provider", got)
	}
	if got := secret.Labels["cluster.core.oam.dev/cluster-endpoint-type"]; got != "Const" {
		t.Errorf("endpoint-type label = %q, want Const: without it the pinned VirtualClusterClient drops the spoke", got)
	}
	want := map[string]string{"provider": "aws", "provider-config": testProviderConfigJSON}
	if len(secret.Data) != len(want) {
		t.Errorf("gateway secret has keys %v, want exactly provider and provider-config", keysOf(secret.Data))
	}
	for key, value := range want {
		if got := string(secret.Data[key]); got != value {
			t.Errorf("data[%q] = %q, want %q", key, got, value)
		}
	}
	for _, key := range []string{"endpoint", "ca.crt", "token", "tls.crt", "tls.key", "proxy-url"} {
		if _, ok := secret.Data[key]; ok {
			t.Errorf("a provider gateway secret must not carry %q", key)
		}
	}
}

func keysOf(data map[string][]byte) []string {
	keys := make([]string, 0, len(data))
	for key := range data {
		keys = append(keys, key)
	}
	return keys
}

var _ = It("ReconcileProviderSpokeConnected", func() {
	t := GinkgoT()
	for name, build := range map[string]func(string) *v1beta1.SpokeCluster{
		"provider arm": providerSpoke,
	} {
		By(name, func() {
			sc := build("spoke-b")
			r := providerReconciler(t, sc, nil)

			res, err := reconcileOnce(t, r, sc)
			if err != nil {
				t.Fatalf("reconcile failed: %v", err)
			}
			if res.RequeueAfter != 30*time.Second {
				t.Errorf("requeue = %s, want the probe interval; a provider spoke has no refresh deadline here", res.RequeueAfter)
			}

			secret := readGatewaySecret(t, r.Client, sc.Name)
			wantProviderSecret(t, secret)
			if got := secret.Annotations[secretOwnerAnnotation]; got != sc.Namespace+"/"+sc.Name {
				t.Errorf("owner annotation = %q", got)
			}
			if !ownedBySpoke(secret, sc) {
				t.Errorf("a detach provider spoke must own its gateway secret")
			}

			latest := readSpoke(t, r, sc)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonProviderResolved)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionTrue, reasonSecretMaterialized)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionTrue, reasonProbeSucceeded)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionInfoSynced, metav1.ConditionTrue, reasonDiscoveryOK)
			if latest.Status.Connection != v1beta1.ConnectionStateConnected {
				t.Errorf("connection = %s, want Connected", latest.Status.Connection)
			}
		})
	}
})

var _ = It("ReconcileProviderSpokeReportsGatewayCause", func() {
	t := GinkgoT()
	cases := map[string]struct {
		code    int32
		reason  string
		message string
	}{
		"gate off":       {503, reasonFeatureDisabled, "feature gate ClusterCredentialProviders is disabled"},
		"not registered": {503, reasonProviderNotRegistered, `provider "aws" is not registered`},
		"incompatible":   {503, reasonProviderIncompatible, "no shared protocol version"},
		"unavailable":    {503, reasonProviderUnavailable, "dial tcp 10.0.0.9:8443: connect: connection refused"},
		"access denied":  {403, reasonAccessDenied, "role arn:aws:iam::222222222222:role/vela-spoke-b is not on the allowlist"},
		"config invalid": {503, reasonConfigInvalid, "roleArn: invalid value"},
	}
	for name, tc := range cases {
		By(name, func() {
			sc := providerSpoke("spoke-b")
			r := providerReconciler(t, sc, gatewayCause(tc.code, tc.reason, tc.message))

			if _, err := reconcileOnce(t, r, sc); err != nil {
				t.Fatalf("a provider refusal is state to report, not a reconcile error: %v", err)
			}
			latest := readSpoke(t, r, sc)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, tc.reason)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonProbeFailed)
			cond := meta.FindStatusCondition(latest.Status.Conditions, v1beta1.SpokeClusterConditionCredentialValid)
			if !strings.Contains(cond.Message, `provider "aws"`) || !strings.Contains(cond.Message, tc.message) {
				t.Errorf("message must name the provider and carry its message, got %q", cond.Message)
			}
			if latest.Status.Connection != v1beta1.ConnectionStateDisconnected {
				t.Errorf("connection = %s, want Disconnected", latest.Status.Connection)
			}
			// The Secret stays: it holds no credential, and removing it would only turn
			// the next answer into "no such cluster".
			wantProviderSecret(t, readGatewaySecret(t, r.Client, sc.Name))
		})
	}
})

var _ = It("ReconcileProviderSpokeProbeFailureWithoutCause", func() {
	t := GinkgoT()
	sc := providerSpoke("spoke-b")
	r := providerReconciler(t, sc, context.DeadlineExceeded)

	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	latest := readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonProbeFailed)
	// Nothing said the credential was the problem, and nothing proved it works.
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionUnknown, reasonProviderPending)

	// A refusal that then turns into a plain timeout must not keep reporting the refusal.
	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) {
		return 0, gatewayCause(403, reasonAccessDenied, "not on the allowlist")
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonAccessDenied)
	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) {
		return 0, context.DeadlineExceeded
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionUnknown, reasonProviderPending)

	// A resolved credential is not un-resolved by an unreachable spoke.
	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) { return time.Millisecond, nil }
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) {
		return 0, context.DeadlineExceeded
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonProviderResolved)
})

var _ = It("RegisterProviderDropsStoredCredential", func() {
	t := GinkgoT()
	sc := providerSpoke("spoke-b")
	// What the kubeconfig path left behind for the same SpokeCluster.
	old := gatewaySecretOwnedBy(sc.Name, sc.Namespace)
	old.Labels = map[string]string{credentialTypeLabel: "ServiceAccountToken"}
	old.Data = map[string][]byte{
		"endpoint":  []byte("https://spoke.example.com"),
		"ca.crt":    []byte("ca-pem"),
		"token":     []byte("tok"),
		"proxy-url": []byte("http://proxy.example.com:3128"),
	}
	r := providerReconciler(t, sc, nil, old)

	ref, err := credential.ProviderRefFor(sc.Spec.Credential)
	if err != nil {
		t.Fatalf("ProviderRefFor: %v", err)
	}
	outcome, err := r.registerProvider(context.Background(), sc, ref)
	if err != nil {
		t.Fatalf("registerProvider: %v", err)
	}
	if outcome != registerUpdated {
		t.Errorf("outcome = %s, want updated", outcome)
	}
	wantProviderSecret(t, readGatewaySecret(t, r.Client, sc.Name))

	// Idempotent: the same spec writes the same bytes.
	outcome, err = r.registerProvider(context.Background(), sc, ref)
	if err != nil {
		t.Fatalf("registerProvider: %v", err)
	}
	if outcome != registerUnchanged {
		t.Errorf("second outcome = %s, want unchanged", outcome)
	}
})

var _ = It("RegisterProviderRefusesForeignSecret", func() {
	t := GinkgoT()
	sc := providerSpoke("spoke-b")
	r := providerReconciler(t, sc, nil, foreignGatewaySecret(sc.Name))

	if _, err := reconcileOnce(t, r, sc); err == nil {
		t.Fatalf("a manually joined cluster's secret must not be overwritten")
	}
	latest := readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reasonRegisterFailed)
	if _, ok := readGatewaySecret(t, r.Client, sc.Name).Data["provider"]; ok {
		t.Errorf("the foreign secret was rewritten")
	}
})

var _ = It("ProviderFailureCause", func() {
	t := GinkgoT()
	for _, reason := range providerFailureReasons {
		got, message, ok := providerFailureCause(gatewayCause(503, reason, "detail for "+reason))
		if !ok || got != reason || message != "detail for "+reason {
			t.Errorf("structured cause %s: got (%q, %q, %v)", reason, got, message, ok)
		}
	}

	// Wrapped errors are still read.
	if got, _, ok := providerFailureCause(fmt.Errorf("probe: %w", gatewayCause(403, reasonAccessDenied, "no"))); !ok || got != reasonAccessDenied {
		t.Errorf("wrapped cause: got (%q, %v)", got, ok)
	}

	// A cause with no message falls back to the Status message.
	noMessage := gatewayCause(503, reasonProviderUnavailable, "")
	if _, message, _ := providerFailureCause(noMessage); message != "cluster-gateway could not get a credential for the cluster" {
		t.Errorf("message fallback = %q", message)
	}

	// CAMismatch is a cause too, though not a credential one: the caller reports it on
	// Connected.
	if got, _, ok := providerFailureCause(gatewayCause(503, reasonCAMismatch, "x509: unknown authority")); !ok || got != reasonCAMismatch {
		t.Errorf("CAMismatch: got (%q, %v)", got, ok)
	}

	// Only details.causes[0] is the gateway's answer.
	second := gatewayCause(503, reasonAccessDenied, "no").(*apierrors.StatusError)
	second.ErrStatus.Details.Causes = append([]metav1.StatusCause{{Type: metav1.CauseTypeUnexpectedServerResponse, Message: "x"}},
		second.ErrStatus.Details.Causes...)

	for name, err := range map[string]error{
		"nil":                    nil,
		"timeout":                context.DeadlineExceeded,
		"spoke 401":              apierrors.NewUnauthorized("token rejected"),
		"spoke 403":              apierrors.NewForbidden(v1beta1.SpokeClusterGVR.GroupResource(), "x", errors.New("rbac")),
		"unrelated cause":        &apierrors.StatusError{ErrStatus: metav1.Status{Code: 500, Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: metav1.CauseTypeUnexpectedServerResponse, Message: "x"}}}}},
		"known reason not first": second,
		// A reason in flattened text is not read: the gateway's answer is the Status.
		"reason only in text": errors.New(`an error on the server ("ProviderNotRegistered: provider \"aws\" is not registered") has prevented the request from succeeding`),
	} {
		if reason, _, ok := providerFailureCause(err); ok {
			t.Errorf("%s: must not be read as a provider cause, got %q", name, reason)
		}
	}
})

// The cause has to survive the real client path, not just a hand-built StatusError: the
// probe goes through client-go, which decides whether to retry and how to decode the body.
// One fake gateway answer per reason, in the shape cluster-gateway sends.
var _ = It("ProbeReadsCauseFromGatewayResponse", func() {
	t := GinkgoT()
	for _, reason := range append(append([]string{}, providerFailureReasons...), reasonCAMismatch) {
		By(reason, func() {
			code := http.StatusServiceUnavailable
			if reason == reasonAccessDenied {
				code = http.StatusForbidden
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if !strings.HasSuffix(req.URL.Path, "/clustergateways/spoke-b/proxy/apis") {
					t.Errorf("unexpected probe path %s", req.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				// What makes client-go retry a 5xx. The probe must not.
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(metav1.Status{
					TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
					Status:   metav1.StatusFailure,
					Code:     int32(code),
					Message:  "cluster-gateway could not get a credential",
					Details: &metav1.StatusDetails{
						RetryAfterSeconds: 1,
						Causes: []metav1.StatusCause{{
							Type:    metav1.CauseType(reason),
							Message: `provider "aws": detail for ` + reason,
						}},
					},
				})
			}))
			defer server.Close()

			sc := providerSpoke("spoke-b")
			r := newTestReconciler(t, sc)
			r.Config = &rest.Config{Host: server.URL}

			start := time.Now()
			_, err := r.probe(context.Background(), sc)
			if err == nil {
				t.Fatalf("probe must fail on a %d", code)
			}
			got, message, ok := providerFailureCause(err)
			if !ok || got != reason {
				t.Fatalf("cause = (%q, %v), want %s; err: %v", got, ok, reason, err)
			}
			if !strings.Contains(message, "detail for "+reason) {
				t.Errorf("message must carry the provider's words, got %q", message)
			}
			if n := calls.Load(); n != 1 {
				t.Errorf("probe made %d requests, want 1: a retried 503 loses the cause to the probe timeout", n)
			}
			if elapsed := time.Since(start); elapsed > 900*time.Millisecond {
				t.Errorf("probe took %s; it must not sleep on Retry-After", elapsed)
			}
		})
	}
})

var _ = It("DiscoverProviderSpokeTakesEndpointFromGateway", func() {
	t := GinkgoT()
	oldEndpoint := getGatewayEndpoint
	defer func() { getGatewayEndpoint = oldEndpoint }()
	stubVersion(t, "v1.31.5-eks")
	stubRunningPods(0, nil)

	sc := providerSpoke("spoke-b")
	r := newTestReconciler(t, sc)
	r.Config = &rest.Config{Host: "https://hub.invalid"}
	r.SpokeReader = spokeWith(t, kubeSystem(testClusterID),
		&corev1.Node{ObjectMeta: objectMeta("ip-10-0-0-1", map[string]string{
			"eks.amazonaws.com/nodegroup": "workers",
			corev1.LabelTopologyRegion:    "us-west-2",
		})})

	getGatewayEndpoint = func(_ context.Context, name string, _ *rest.Config) (string, error) {
		if name != sc.Name {
			t.Errorf("endpoint read for %q, want %q", name, sc.Name)
		}
		return "https://ABCDEF.gr7.us-west-2.eks.amazonaws.com", nil
	}
	info, err := r.discover(context.Background(), sc, nil, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if info.APIServerEndpoint != "https://ABCDEF.gr7.us-west-2.eks.amazonaws.com" {
		t.Errorf("endpoint = %q, want the one cluster-gateway holds", info.APIServerEndpoint)
	}
	if info.Region != "us-west-2" || info.Platform != "eks" {
		t.Errorf("region/platform = %q/%q, want them inferred from the nodes", info.Region, info.Platform)
	}

	// A gateway that does not show the endpoint keeps the last known one and does not
	// fail discovery. "Last known" means recorded for the spec the object has now.
	sc.Status.ObservedGeneration = sc.Generation
	sc.Status.ClusterInfo = &v1beta1.SpokeClusterInfo{APIServerEndpoint: "https://last-known.example.com"}
	getGatewayEndpoint = func(context.Context, string, *rest.Config) (string, error) {
		return "", errors.New("forbidden")
	}
	info, err = r.discover(context.Background(), sc, nil, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("discover must not fail over a display field: %v", err)
	}
	if info.APIServerEndpoint != "https://last-known.example.com" {
		t.Errorf("endpoint = %q, want the last known one", info.APIServerEndpoint)
	}
})

// Moving a spoke back from a provider to a kubeconfig must drop the endpoint-type label
// with the provider keys: next to a real endpoint, readers would show "Const" instead.
var _ = It("RegisterStaticAfterProviderDropsEndpointTypeLabel", func() {
	t := GinkgoT()
	sc := providerSpoke("spoke-b")
	r := providerReconciler(t, sc, nil)
	ref, err := credential.ProviderRefFor(sc.Spec.Credential)
	if err != nil {
		t.Fatalf("ProviderRefFor: %v", err)
	}
	if _, err := r.registerProvider(context.Background(), sc, ref); err != nil {
		t.Fatalf("registerProvider: %v", err)
	}

	if _, err := r.register(context.Background(), sc, tokenCredential()); err != nil {
		t.Fatalf("register: %v", err)
	}
	secret := readGatewaySecret(t, r.Client, sc.Name)
	if _, ok := secret.Labels["cluster.core.oam.dev/cluster-endpoint-type"]; ok {
		t.Errorf("a static gateway secret must not keep the provider endpoint-type label")
	}
	if got := secret.Labels[credentialTypeLabel]; got != "ServiceAccountToken" {
		t.Errorf("credential-type label = %q, want ServiceAccountToken", got)
	}
	for _, key := range []string{"provider", "provider-config"} {
		if _, ok := secret.Data[key]; ok {
			t.Errorf("a static gateway secret must not carry %q", key)
		}
	}
	if string(secret.Data["endpoint"]) != "https://spoke.example.com" {
		t.Errorf("endpoint = %q", secret.Data["endpoint"])
	}
})

// A SpokeCluster switched from a kubeconfig to a provider, or from one provider config to
// another, may now name a different cluster. The endpoint in status belongs to the old
// one and must not be reported for the new one when cluster-gateway has none to show.
var _ = It("DiscoverProviderSpokeDropsEndpointOfPreviousCredential", func() {
	t := GinkgoT()
	oldEndpoint := getGatewayEndpoint
	defer func() { getGatewayEndpoint = oldEndpoint }()
	stubVersion(t, "v1.31.5-eks")
	stubRunningPods(0, nil)
	getGatewayEndpoint = func(context.Context, string, *rest.Config) (string, error) { return "", nil }

	// Status as the kubeconfig path left it at generation 1; the credential was then
	// changed to a provider, which moved the object to generation 2.
	sc := providerSpoke("spoke-b")
	sc.Generation = 2
	sc.Status.ObservedGeneration = 1
	sc.Status.ClusterInfo = &v1beta1.SpokeClusterInfo{APIServerEndpoint: "https://old-kubeconfig-cluster.example.com:6443"}
	r := newTestReconciler(t, sc)
	r.Config = &rest.Config{Host: "https://hub.invalid"}

	info, err := r.discover(context.Background(), sc, nil, time.Millisecond)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if info.APIServerEndpoint != "" {
		t.Errorf("endpoint = %q, want empty: it was recorded for a different credential", info.APIServerEndpoint)
	}

	// The whole loop: connected through a kubeconfig, then switched to a provider whose
	// endpoint cluster-gateway does not show.
	loop := connectableSpoke("spoke-switch")
	lr := connectedReconciler(t, loop)
	lr.discoverFn = nil
	lr.Config = &rest.Config{Host: "https://hub.invalid"}
	if _, err := reconcileOnce(t, lr, loop); err != nil {
		t.Fatalf("kubeconfig pass: %v", err)
	}
	before := readSpoke(t, lr, loop)
	if before.Status.ClusterInfo == nil || before.Status.ClusterInfo.APIServerEndpoint != "https://spoke.example.com" {
		t.Fatalf("kubeconfig pass must record its endpoint, got %+v", before.Status.ClusterInfo)
	}
	before.Spec.Credential = providerSpoke("x").Spec.Credential
	before.Generation++
	if err := lr.Update(context.Background(), before); err != nil {
		t.Fatalf("switch credential: %v", err)
	}
	for pass := 1; pass <= 2; pass++ {
		if _, err := reconcileOnce(t, lr, loop); err != nil {
			t.Fatalf("provider pass %d: %v", pass, err)
		}
		after := readSpoke(t, lr, loop)
		if after.Status.ClusterInfo == nil || after.Status.ClusterInfo.APIServerEndpoint != "" {
			t.Errorf("provider pass %d: endpoint = %+v, want empty", pass, after.Status.ClusterInfo)
		}
	}
})

// A spoke whose serving certificate does not verify against the CA the provider returned
// is not a credential failure: Connected=False with CAMismatch, and CredentialValid keeps
// what it said.
var _ = It("ReconcileProviderSpokeReportsCAMismatchOnConnected", func() {
	t := GinkgoT()
	sc := providerSpoke("spoke-b")
	r := providerReconciler(t, sc, nil)
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) {
		return 0, gatewayCause(503, reasonCAMismatch, "x509: certificate signed by unknown authority")
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("a CA mismatch is state to report, not a reconcile error: %v", err)
	}
	latest := readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonCAMismatch)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonProviderResolved)
	cond := meta.FindStatusCondition(latest.Status.Conditions, v1beta1.SpokeClusterConditionConnected)
	if !strings.Contains(cond.Message, `provider "aws"`) || !strings.Contains(cond.Message, "unknown authority") {
		t.Errorf("message must name the provider and carry the gateway's message, got %q", cond.Message)
	}
	if latest.Status.Connection != v1beta1.ConnectionStateDisconnected {
		t.Errorf("connection = %s, want Disconnected", latest.Status.Connection)
	}

	// After a credential refusal, a CA mismatch does not keep the refusal.
	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) {
		return 0, gatewayCause(403, reasonAccessDenied, "not on the allowlist")
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) {
		return 0, gatewayCause(503, reasonCAMismatch, "x509: certificate signed by unknown authority")
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	latest = readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonCAMismatch)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionUnknown, reasonProviderPending)
})

var _ = It("ProviderRegistrationSecretIsNeverTouched", func() {
	t := GinkgoT()
	sc := providerSpoke("cluster-credential-provider-aws")
	// A provider registration that a SpokeCluster of the same name once wrote over: it
	// carries this SpokeCluster's owner annotation and a credential-type label.
	registration := gatewaySecretOwnedBy(sc.Name, sc.Namespace)
	registration.Labels[credential.LabelKeyProviderRegistration] = "aws"
	registration.Data = map[string][]byte{"endpoint": []byte("https://provider-aws:8443"), "schema.json": []byte(`{}`)}
	r := providerReconciler(t, sc, nil, registration)

	latest := func() *corev1.Secret { return readGatewaySecret(t, r.Client, sc.Name) }

	ref, err := credential.ProviderRefFor(sc.Spec.Credential)
	if err != nil {
		t.Fatalf("ProviderRefFor: %v", err)
	}
	if _, err := r.registerProvider(context.Background(), sc, ref); err == nil ||
		!strings.Contains(err.Error(), "registration of credential provider") {
		t.Errorf("registerProvider error = %v, want a refusal naming the provider registration", err)
	}
	if err := r.deleteGatewaySecret(context.Background(), sc); err != nil {
		t.Errorf("deleteGatewaySecret: %v", err)
	}
	if err := r.reapGatewaySecretIfOwnerGone(context.Background(), latest()); err != nil {
		t.Errorf("janitor: %v", err)
	}
	if !secretExists(t, r.Client, sc.Name) {
		t.Fatalf("a provider registration was deleted")
	}
	if _, ok := latest().Data["schema.json"]; !ok {
		t.Fatalf("a provider registration was rewritten")
	}

	// A full pass refuses the name before it reaches the Secret.
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonSpecInvalid)
	if _, ok := latest().Data["schema.json"]; !ok {
		t.Fatalf("a provider registration was rewritten by reconcile")
	}
})

// The registration guard holds on every path that deletes a gateway Secret: reconcileDelete,
// the janitor once the owner is gone, and holdGatewaySecret.
var _ = It("ProviderRegistrationSecretSurvivesEveryDeletePath", func() {
	t := GinkgoT()
	registration := func(sc *v1beta1.SpokeCluster) *corev1.Secret {
		s := gatewaySecretOwnedBy(sc.Name, sc.Namespace)
		s.Labels[credential.LabelKeyProviderRegistration] = "aws"
		s.Data = map[string][]byte{"schema.json": []byte(`{}`)}
		return s
	}

	By("reconcileDelete", func() {
		sc := deletingSpoke("cluster-credential-provider-aws", v1beta1.SpokeDeletionPolicyDetach)
		r := newTestReconciler(t, sc, registration(sc))
		if _, err := r.reconcileDelete(context.Background(), sc); err != nil {
			t.Fatalf("reconcileDelete: %v", err)
		}
		if !secretExists(t, r.Client, sc.Name) {
			t.Fatalf("reconcileDelete deleted a provider registration")
		}
	})

	By("the janitor, with the owner gone", func() {
		sc := providerSpoke("cluster-credential-provider-aws")
		secret := registration(sc)
		r := newTestReconciler(t, secret)
		if err := r.reapGatewaySecretIfOwnerGone(context.Background(), readGatewaySecret(t, r.Client, sc.Name)); err != nil {
			t.Fatalf("janitor: %v", err)
		}
		if !secretExists(t, r.Client, sc.Name) {
			t.Fatalf("the janitor deleted a provider registration")
		}
	})

	By("holdGatewaySecret", func() {
		sc := configFromSpoke("cluster-credential-provider-aws", "absent")
		r := providerReconciler(t, sc, nil, registration(sc))
		status := sc.Status.DeepCopy()
		if err := r.holdGatewaySecret(context.Background(), sc, status, reasonConfigRefNotFound); err != nil {
			t.Fatalf("holdGatewaySecret: %v", err)
		}
		if !secretExists(t, r.Client, sc.Name) {
			t.Fatalf("holdGatewaySecret deleted a provider registration")
		}
	})
})

// deleteGatewaySecret deletes exactly the Secret it checked: UID and resourceVersion.
var _ = It("DeleteGatewaySecretUsesPreconditions", func() {
	t := GinkgoT()
	sc := spoke("spoke-pre", v1beta1.SpokeDeletionPolicyDetach)
	r := newTestReconciler(t, sc, gatewaySecret(sc.Name))
	var pre *metav1.Preconditions
	r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			pre = (&client.DeleteOptions{}).ApplyOptions(opts).Preconditions
			return c.Delete(ctx, obj, opts...)
		},
	})
	if err := r.deleteGatewaySecret(context.Background(), sc); err != nil {
		t.Fatalf("deleteGatewaySecret: %v", err)
	}
	if pre == nil || pre.UID == nil || pre.ResourceVersion == nil || *pre.ResourceVersion == "" {
		t.Fatalf("preconditions = %+v, want UID and resourceVersion", pre)
	}
})

// A kubeconfig spoke switched to a provider whose registration fails must not keep the
// kubeconfig arm's CredentialValid=True Materialized: nothing was materialized for the
// provider, and no probe has gone through.
var _ = It("ArmSwitchWithFailedProviderRegistrationDropsTheKubeconfigCondition", func() {
	t := GinkgoT()
	sc := connectableSpoke("spoke-switch-fail")
	r := connectedReconciler(t, sc)
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("kubeconfig pass: %v", err)
	}
	wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonMaterialized)

	latest := readSpoke(t, r, sc)
	latest.Spec.Credential = providerSpoke(sc.Name).Spec.Credential
	latest.Generation++
	if err := r.Update(context.Background(), latest); err != nil {
		t.Fatalf("switch to provider: %v", err)
	}
	failSecretWrite := func(obj client.Object) error {
		if _, ok := obj.(*corev1.Secret); ok {
			return errors.New("admission webhook denied the request")
		}
		return nil
	}
	r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if err := failSecretWrite(obj); err != nil {
				return err
			}
			return c.Update(ctx, obj, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if err := failSecretWrite(obj); err != nil {
				return err
			}
			return c.Create(ctx, obj, opts...)
		},
	})

	if _, err := reconcileOnce(t, r, sc); err == nil {
		t.Fatal("Reconcile returned nil, want the registration error")
	}
	latest = readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reasonRegisterFailed)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionUnknown, reasonProviderPending)
})
