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
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// configFromSpoke is a provider spoke that takes region and roleArn from a ConfigMap and
// only clusterName inline.
func configFromSpoke(name, configMap string) *v1beta1.SpokeCluster {
	sc := providerSpoke(name)
	sc.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: []byte(`{"clusterName":"` + name + `"}`)}
	sc.Spec.Credential.CredentialProvider.ConfigFrom = []v1beta1.ConfigSource{
		{ConfigMapRef: &v1beta1.ConfigKeyRef{Name: configMap, Key: "config"}},
	}
	return sc
}

func accountConfigMap(namespace, region string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "account", Namespace: namespace},
		Data:       map[string]string{"config": "region: " + region + "\nroleArn: arn:aws:iam::1:role/r\n"},
	}
}

var _ = It("ReconcileProviderSpokeMergesConfigFrom", func() {
	t := GinkgoT()
	sc := configFromSpoke("spoke-cf", "account")
	cm := accountConfigMap(sc.Namespace, "us-east-1")
	r := providerReconciler(t, sc, nil, cm)

	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	want := `{"clusterName":"spoke-cf","region":"us-east-1","roleArn":"arn:aws:iam::1:role/r"}`
	if got := string(readGatewaySecret(t, r.Client, sc.Name).Data["provider-config"]); got != want {
		t.Fatalf("provider-config = %s, want %s", got, want)
	}
	wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonProviderResolved)

	// A change to the ConfigMap is merged again on the next pass.
	cm.Data["config"] = "region: eu-west-1\nroleArn: arn:aws:iam::1:role/r\n"
	if err := r.Update(context.Background(), cm); err != nil {
		t.Fatalf("update configmap: %v", err)
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("second reconcile failed: %v", err)
	}
	want = `{"clusterName":"spoke-cf","region":"eu-west-1","roleArn":"arn:aws:iam::1:role/r"}`
	if got := string(readGatewaySecret(t, r.Client, sc.Name).Data["provider-config"]); got != want {
		t.Fatalf("provider-config after change = %s, want %s", got, want)
	}
})

var _ = It("ReconcileProviderSpokeWithMissingConfigRef", func() {
	t := GinkgoT()
	sc := configFromSpoke("spoke-missing", "absent")
	r := providerReconciler(t, sc, nil)
	r.probeFn = func(_ context.Context, _ *v1beta1.SpokeCluster) (time.Duration, error) {
		t.Errorf("a spoke whose config cannot be built must not be probed")
		return 0, nil
	}

	res, err := reconcileOnce(t, r, sc)
	if err != nil {
		t.Fatalf("a missing reference is state to report, not an error: %v", err)
	}
	if res.RequeueAfter != 30*time.Second {
		t.Errorf("requeue = %s, want the probe interval", res.RequeueAfter)
	}
	latest := readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonConfigRefNotFound)
	cond := meta.FindStatusCondition(latest.Status.Conditions, v1beta1.SpokeClusterConditionCredentialValid)
	if want := "ConfigMap " + sc.Namespace + "/absent not found"; cond.Message != want {
		t.Errorf("message = %q, want %q", cond.Message, want)
	}
	if secretExists(t, r.Client, sc.Name) {
		t.Errorf("no gateway secret may be written without the full config")
	}
})

// A referenced value that is not a JSON or YAML object is a config error, not a missing
// reference, and is retried with backoff.
var _ = It("ReconcileProviderSpokeReportsAnInvalidConfigFromValue", func() {
	t := GinkgoT()
	sc := configFromSpoke("spoke-badvalue", "account")
	cm := accountConfigMap(sc.Namespace, "us-east-1")
	cm.Data["config"] = "[1,2]"
	r := providerReconciler(t, sc, nil, cm)

	if _, err := reconcileOnce(t, r, sc); err == nil {
		t.Fatal("Reconcile returned nil, want an error so a bad value is retried with backoff")
	}
	latest := readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonConfigInvalid)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reasonConfigInvalid)
})

var _ = It("MapConfigMapEnqueuesReferringSpokes", func() {
	t := GinkgoT()
	a := configFromSpoke("cf-a", "account")
	b := configFromSpoke("cf-b", "account")
	other := configFromSpoke("cf-other", "different")
	r := newTestReconciler(t, a, b, other, connectableSpoke("kubeconfig-spoke"))

	reqs := r.mapConfigMap(context.Background(), &metav1.PartialObjectMetadata{
		ObjectMeta: metav1.ObjectMeta{Name: "account", Namespace: a.Namespace},
	})
	got := map[string]bool{}
	for _, req := range reqs {
		got[req.Name] = true
	}
	if len(reqs) != 2 || !got["cf-a"] || !got["cf-b"] {
		t.Fatalf("requests = %v, want cf-a and cf-b", reqs)
	}

	// A ConfigMap of the same name in another namespace is not referenced.
	if reqs := r.mapConfigMap(context.Background(), &metav1.PartialObjectMetadata{
		ObjectMeta: metav1.ObjectMeta{Name: "account", Namespace: "elsewhere"},
	}); len(reqs) != 0 {
		t.Fatalf("requests = %v, want none for another namespace", reqs)
	}
})

var _ = It("ArmSwitchWithMissingConfigRefRevokesStaticSecret", func() {
	t := GinkgoT()
	sc := configFromSpoke("spoke-switch", "absent")
	// What the kubeconfig arm left behind one generation ago: a token in the hub.
	old := gatewaySecretOwnedBy(sc.Name, sc.Namespace)
	r := providerReconciler(t, sc, nil, old)

	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("a missing reference is state to report, not an error: %v", err)
	}
	if secretExists(t, r.Client, sc.Name) {
		t.Fatalf("the previous credential's gateway secret must not outlive an arm switch whose config cannot be built")
	}
	latest := readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonConfigRefNotFound)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionFalse, reasonConfigRefNotFound)
})

var _ = It("MissingConfigRefKeepsLastProviderSecret", func() {
	t := GinkgoT()
	sc := configFromSpoke("spoke-keep", "absent")
	last := gatewaySecretOwnedBy(sc.Name, sc.Namespace)
	last.Labels = map[string]string{credentialTypeLabel: "Provider"}
	last.Data = map[string][]byte{"provider": []byte("aws"), "provider-config": []byte(`{"region":"us-east-1"}`)}
	setCondition(&sc.Status, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionTrue, reasonSecretMaterialized, "gateway secret is up to date")
	r := providerReconciler(t, sc, nil, last)

	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("a missing reference is state to report, not an error: %v", err)
	}
	if got := string(readGatewaySecret(t, r.Client, sc.Name).Data["provider-config"]); got != `{"region":"us-east-1"}` {
		t.Fatalf("provider-config = %s, want the last good config", got)
	}
	latest := readSpoke(t, r, sc)
	cond := meta.FindStatusCondition(latest.Status.Conditions, v1beta1.SpokeClusterConditionRegistered)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Message == "gateway secret is up to date" {
		t.Fatalf("Registered = %+v, must not claim the secret is up to date", cond)
	}
})

// holdGatewaySecret's message says what it did: a Secret it may not touch is left in place
// and named, and a kept provider Secret names the provider it still asks.
var _ = It("HoldGatewaySecretMessages", func() {
	t := GinkgoT()
	registered := func(sc *v1beta1.SpokeCluster, objs ...client.Object) *metav1.Condition {
		r := providerReconciler(t, sc, nil, objs...)
		status := sc.Status.DeepCopy()
		if err := r.holdGatewaySecret(context.Background(), sc, status, reasonConfigRefNotFound); err != nil {
			t.Fatalf("holdGatewaySecret: %v", err)
		}
		return meta.FindStatusCondition(status.Conditions, v1beta1.SpokeClusterConditionRegistered)
	}

	sc := configFromSpoke("spoke-foreign", "absent")
	cond := registered(sc, foreignGatewaySecret(sc.Name))
	if cond == nil || cond.Status != metav1.ConditionFalse || !strings.Contains(cond.Message, "not managed by this SpokeCluster") {
		t.Errorf("foreign secret: Registered = %+v, want False naming the secret left in place", cond)
	}

	sc = configFromSpoke("spoke-other-provider", "absent")
	kept := gatewaySecretOwnedBy(sc.Name, sc.Namespace)
	kept.Labels = map[string]string{credentialTypeLabel: "Provider"}
	kept.Data = map[string][]byte{"provider": []byte("gcp"), "provider-config": []byte(`{}`)}
	cond = registered(sc, kept)
	if cond == nil || cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, `provider "gcp"`) {
		t.Errorf("kept provider secret: Registered = %+v, want True naming provider gcp", cond)
	}
})

// secretConfigSpoke is a provider spoke that takes its shared settings from a Secret.
func secretConfigSpoke(name, secret string) *v1beta1.SpokeCluster {
	sc := providerSpoke(name)
	sc.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: []byte(`{"clusterName":"` + name + `"}`)}
	sc.Spec.Credential.CredentialProvider.ConfigFrom = []v1beta1.ConfigSource{
		{SecretRef: &v1beta1.ConfigKeyRef{Name: secret, Key: "config"}},
	}
	return sc
}

var _ = Describe("configFrom Secret watch", func() {
	names := func(reqs []reconcile.Request) []string {
		out := make([]string, 0, len(reqs))
		for _, req := range reqs {
			out = append(out, req.Namespace+"/"+req.Name)
		}
		return out
	}
	secretMeta := func(namespace, name string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	}

	It("indexes the Secrets a provider spoke's configFrom refers to, and nothing else", func() {
		sc := secretConfigSpoke("cf-index", "shared")
		sc.Spec.Credential.CredentialProvider.ConfigFrom = append(sc.Spec.Credential.CredentialProvider.ConfigFrom,
			v1beta1.ConfigSource{ConfigMapRef: &v1beta1.ConfigKeyRef{Name: "account", Key: "config"}})
		Expect(configSecretRefIndexKeys(sc)).To(ConsistOf(sc.Namespace + "/shared"))
		Expect(configMapRefIndexKeys(sc)).To(ConsistOf(sc.Namespace + "/account"))
		Expect(configSecretRefIndexKeys(connectableSpoke("kubeconfig-spoke"))).To(BeEmpty())
	})

	It("enqueues every SpokeCluster whose configFrom refers to the Secret", func() {
		a := secretConfigSpoke("cfs-a", "shared")
		b := secretConfigSpoke("cfs-b", "shared")
		other := secretConfigSpoke("cfs-other", "different")
		byConfigMap := configFromSpoke("cfs-configmap", "shared")
		r := newTestReconciler(GinkgoT(), a, b, other, byConfigMap)

		Expect(names(r.mapConfigFromSecret(context.Background(), secretMeta(a.Namespace, "shared")))).
			To(ConsistOf(a.Namespace+"/cfs-a", b.Namespace+"/cfs-b"), "a ConfigMap of the same name is not the Secret")
		Expect(r.mapConfigFromSecret(context.Background(), secretMeta("elsewhere", "shared"))).
			To(BeEmpty(), "a Secret of the same name in another namespace is not referenced")
	})

	It("enqueues the readers of a source Secret through either arm, each once", func() {
		kube := connectableSpoke("src-kube")
		provider := secretConfigSpoke("src-provider", kube.Spec.Credential.Kubeconfig.SecretRef.Name)
		twice := secretConfigSpoke("src-twice", kube.Spec.Credential.Kubeconfig.SecretRef.Name)
		twice.Spec.Credential.CredentialProvider.ConfigFrom = append(twice.Spec.Credential.CredentialProvider.ConfigFrom,
			twice.Spec.Credential.CredentialProvider.ConfigFrom[0])
		r := newTestReconciler(GinkgoT(), kube, provider, twice)

		reqs := r.mapSourceSecret(context.Background(), secretMeta(kube.Namespace, kube.Spec.Credential.Kubeconfig.SecretRef.Name))
		Expect(names(reqs)).To(ConsistOf(
			kube.Namespace+"/src-kube", provider.Namespace+"/src-provider", twice.Namespace+"/src-twice"))
	})

	It("merges a changed Secret again on the pass the watch triggers", func() {
		t := GinkgoT()
		sc := secretConfigSpoke("spoke-cfs", "shared")
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: sc.Namespace},
			Data:       map[string][]byte{"config": []byte("region: us-east-1\nroleArn: arn:aws:iam::1:role/r\n")},
		}
		r := providerReconciler(t, sc, nil, secret)
		_, err := reconcileOnce(t, r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(readGatewaySecret(t, r.Client, sc.Name).Data["provider-config"])).
			To(Equal(`{"clusterName":"spoke-cfs","region":"us-east-1","roleArn":"arn:aws:iam::1:role/r"}`))

		secret.Data["config"] = []byte("region: eu-west-1\nroleArn: arn:aws:iam::1:role/r\n")
		Expect(r.Update(context.Background(), secret)).To(Succeed())
		reqs := r.mapSourceSecret(context.Background(), secret)
		Expect(names(reqs)).To(ConsistOf(sc.Namespace + "/spoke-cfs"))
		_, err = reconcileOnce(t, r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(readGatewaySecret(t, r.Client, sc.Name).Data["provider-config"])).
			To(Equal(`{"clusterName":"spoke-cfs","region":"eu-west-1","roleArn":"arn:aws:iam::1:role/r"}`))
	})
})
