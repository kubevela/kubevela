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
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

// The provider spoke settings are copied to the same annotations on the gateway Secret,
// never as data keys, and other annotations on the Secret are left alone.
var _ = Describe("Provider spoke setting annotations", func() {
	settings := map[string]string{
		credential.AnnotationTokenRefreshInterval: "5m",
		credential.AnnotationDescribeInterval:     "10m",
		credential.AnnotationCARetention:          "72h",
	}

	register := func(r *Reconciler, sc *v1beta1.SpokeCluster) *corev1.Secret {
		ref, err := credential.ProviderRefFor(sc.Spec.Credential)
		Expect(err).NotTo(HaveOccurred())
		_, err = r.registerProvider(context.Background(), sc, ref)
		Expect(err).NotTo(HaveOccurred())
		return readGatewaySecret(GinkgoT(), r.Client, sc.Name)
	}

	It("copies them to the Secret annotations and keeps other annotations", func() {
		sc := providerSpoke("spoke-b")
		sc.Annotations = map[string]string{"example.com/not-a-setting": "x"}
		for k, v := range settings {
			sc.Annotations[k] = v
		}
		r := providerReconciler(GinkgoT(), sc, nil)

		secret := register(r, sc)
		for k, v := range settings {
			Expect(secret.Annotations).To(HaveKeyWithValue(k, v))
			Expect(secret.Data).NotTo(HaveKey(k))
		}
		Expect(secret.Data).To(HaveLen(2), "only provider and provider-config are data keys")
		Expect(secret.Annotations).NotTo(HaveKey("example.com/not-a-setting"),
			"a SpokeCluster annotation that is not a setting is not copied")

		// Someone else annotates the Secret; the next write keeps it.
		secret.Annotations["example.com/added-by-someone"] = "keep"
		Expect(r.Update(context.Background(), secret)).To(Succeed())

		// One setting removed, one changed.
		delete(sc.Annotations, credential.AnnotationCARetention)
		sc.Annotations[credential.AnnotationDescribeInterval] = "15m"
		secret = register(r, sc)
		Expect(secret.Annotations).NotTo(HaveKey(credential.AnnotationCARetention))
		Expect(secret.Annotations).To(HaveKeyWithValue(credential.AnnotationDescribeInterval, "15m"))
		Expect(secret.Annotations).To(HaveKeyWithValue(credential.AnnotationTokenRefreshInterval, "5m"))
		Expect(secret.Annotations).To(HaveKeyWithValue("example.com/added-by-someone", "keep"))
		Expect(secret.Annotations).To(HaveKey(secretOwnerAnnotation))
	})

	It("reports a settings change as a Secret rewrite", func() {
		sc := providerSpoke("spoke-b")
		r := providerReconciler(GinkgoT(), sc, nil)
		register(r, sc)

		sc.Annotations = map[string]string{credential.AnnotationDescribeInterval: "10m"}
		ref, err := credential.ProviderRefFor(sc.Spec.Credential)
		Expect(err).NotTo(HaveOccurred())
		outcome, err := r.registerProvider(context.Background(), sc, ref)
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome).To(Equal(registerUpdated))
	})

	It("drops them when the spoke moves to a kubeconfig", func() {
		sc := providerSpoke("spoke-b")
		sc.Annotations = map[string]string{}
		for k, v := range settings {
			sc.Annotations[k] = v
		}
		r := providerReconciler(GinkgoT(), sc, nil)
		register(r, sc)

		_, err := r.register(context.Background(), sc, tokenCredential())
		Expect(err).NotTo(HaveOccurred())
		secret := readGatewaySecret(GinkgoT(), r.Client, sc.Name)
		for k := range settings {
			Expect(secret.Annotations).NotTo(HaveKey(k))
		}
	})

	It("are copied by a full reconcile pass", func() {
		sc := providerSpoke("spoke-b")
		sc.Annotations = map[string]string{credential.AnnotationTokenRefreshInterval: "2m"}
		r := providerReconciler(GinkgoT(), sc, nil)
		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		secret := readGatewaySecret(GinkgoT(), r.Client, sc.Name)
		Expect(secret.Annotations).To(HaveKeyWithValue(credential.AnnotationTokenRefreshInterval, "2m"))
	})
})

// withClusterID makes the stub inventory carry a cluster ID, so an inventory pass is due
// only when the inventory interval has passed (see inventoryDue).
func withClusterID(r *Reconciler) *Reconciler {
	discover := r.discoverFn
	r.discoverFn = func(ctx context.Context, sc *v1beta1.SpokeCluster, m *credential.Materialized, latency time.Duration) (*v1beta1.SpokeClusterInfo, error) {
		info, err := discover(ctx, sc, m, latency)
		if info != nil {
			info.ClusterID = "uid-1"
		}
		return info, err
	}
	return r
}

var _ = Describe("Cloud status", func() {
	observed := metav1.NewTime(time.Date(2026, 12, 1, 10, 15, 0, 0, time.UTC))
	updating := &v1beta1.SpokeClusterCloudStatus{
		Phase:      v1beta1.SpokeCloudPhaseUpdating,
		Version:    "1.35",
		ObservedAt: &observed,
	}

	It("reads status.cloud from the raw ClusterGateway object", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			defer GinkgoRecover()
			Expect(req.Method).To(Equal(http.MethodGet))
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(req.URL.Path, "/apis/cluster.core.oam.dev/v1alpha1/clustergateways/spoke-b"):
				_, _ = w.Write([]byte(`{"apiVersion":"cluster.core.oam.dev/v1alpha1","kind":"ClusterGateway",
					"metadata":{"name":"spoke-b"},
					"spec":{"access":{"endpoint":{"type":"Const","const":{"address":"https://x.example.com"}}}},
					"status":{"healthy":false,"cloud":{"phase":"Degraded","version":"1.36",
						"observedAt":"2026-12-01T10:15:00Z",
						"issues":[{"code":"Ec2SubnetNotFound","message":"subnet gone","severity":"Error"}]}}}`))
			case strings.HasSuffix(req.URL.Path, "/clustergateways/kube-spoke"):
				_, _ = w.Write([]byte(`{"apiVersion":"cluster.core.oam.dev/v1alpha1","kind":"ClusterGateway",
					"metadata":{"name":"kube-spoke"},"status":{"healthy":true}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		cloud, err := gatewayCloud(context.Background(), "spoke-b", &rest.Config{Host: server.URL})
		Expect(err).NotTo(HaveOccurred())
		Expect(cloud).NotTo(BeNil())
		Expect(cloud.Phase).To(Equal(v1beta1.SpokeCloudPhaseDegraded))
		Expect(cloud.Version).To(Equal("1.36"))
		Expect(cloud.ObservedAt.Time.Equal(observed.Time)).To(BeTrue())
		Expect(cloud.Issues).To(Equal([]v1beta1.SpokeClusterCloudIssue{
			{Code: "Ec2SubnetNotFound", Message: "subnet gone", Severity: "Error"}}))

		cloud, err = gatewayCloud(context.Background(), "kube-spoke", &rest.Config{Host: server.URL})
		Expect(err).NotTo(HaveOccurred())
		Expect(cloud).To(BeNil(), "an object with no status.cloud gives none")

		_, err = gatewayCloud(context.Background(), "missing", &rest.Config{Host: server.URL})
		Expect(err).To(HaveOccurred())
	})

	DescribeTable("maps the phase onto the values the CRD allows",
		func(in string, want v1beta1.SpokeCloudPhase) {
			Expect(cloudPhase(in)).To(Equal(want))
		},
		Entry("a known phase", "Updating", v1beta1.SpokeCloudPhaseUpdating),
		Entry("an unknown phase", "Rebooting", v1beta1.SpokeCloudPhaseUnknown),
		Entry("no phase", "", v1beta1.SpokeCloudPhaseUnknown),
	)

	DescribeTable("maps the issue severity onto the values the CRD allows",
		func(in, want string) {
			Expect(cloudIssueSeverity(in)).To(Equal(want))
		},
		Entry("Error", "Error", "Error"),
		Entry("Warning", "Warning", "Warning"),
		Entry("lower case", "error", "Error"),
		Entry("upper case", "WARNING", "Warning"),
		Entry("an unknown severity", "Warn", ""),
		Entry("no severity", "", ""),
	)

	It("is copied to the SpokeCluster at each inventory pass, and written only when it changes", func() {
		var reads int
		cloud := updating
		getGatewayCloud = func(_ context.Context, name string, _ *rest.Config) (*v1beta1.SpokeClusterCloudStatus, error) {
			reads++
			Expect(name).To(Equal("spoke-b"))
			return cloud.DeepCopy(), nil
		}
		sc := providerSpoke("spoke-b")
		r := withClusterID(providerReconciler(GinkgoT(), sc, nil))
		r.inventoryInterval = time.Hour

		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		got := readSpoke(GinkgoT(), r, sc)
		Expect(got.Status.Cloud).NotTo(BeNil())
		Expect(got.Status.Cloud.Phase).To(Equal(v1beta1.SpokeCloudPhaseUpdating))
		Expect(got.Status.Cloud.Version).To(Equal("1.35"))
		Expect(reads).To(Equal(1))

		// Within the inventory interval the gateway is not read again.
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(reads).To(Equal(1))

		// The interval passed: read again. The same answer is no status change.
		r.inventoryInterval = 0
		prev := readSpoke(GinkgoT(), r, sc).Status
		next := *prev.DeepCopy()
		next.Cloud = cloud.DeepCopy()
		Expect(statusNeedsWrite(prev, next)).To(BeFalse())
		ready := *updating
		ready.Phase = v1beta1.SpokeCloudPhaseReady
		next.Cloud = &ready
		Expect(statusNeedsWrite(prev, next)).To(BeTrue())

		cloud = &ready
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(reads).To(Equal(2))
		Expect(readSpoke(GinkgoT(), r, sc).Status.Cloud.Phase).To(Equal(v1beta1.SpokeCloudPhaseReady))
	})

	It("is copied in the inventory pass, also inside its own read interval", func() {
		var reads int
		getGatewayCloud = func(context.Context, string, *rest.Config) (*v1beta1.SpokeClusterCloudStatus, error) {
			reads++
			return updating.DeepCopy(), nil
		}
		sc := providerSpoke("spoke-b")
		r := withClusterID(providerReconciler(GinkgoT(), sc, nil))
		r.inventoryInterval = time.Hour
		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(reads).To(Equal(1))
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(reads).To(Equal(1), "no inventory pass and no read inside the interval")

		// The cloud status was read a moment ago, but the inventory is due: the inventory
		// pass copies the cloud status as well, so the two stay in step.
		latest := readSpoke(GinkgoT(), r, sc)
		Expect(latest.Status.ClusterInfo).NotTo(BeNil())
		old := metav1.NewTime(time.Now().Add(-2 * time.Hour))
		latest.Status.ClusterInfo.LastSyncedTime = &old
		Expect(r.Status().Update(context.Background(), latest)).To(Succeed())
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(reads).To(Equal(2))
		synced := readSpoke(GinkgoT(), r, sc).Status.ClusterInfo.LastSyncedTime
		Expect(synced.Time.After(old.Time)).To(BeTrue(), "the inventory pass ran")
	})

	It("is read with the probe timeout as its deadline", func() {
		var deadline time.Time
		var hasDeadline bool
		getGatewayCloud = func(ctx context.Context, _ string, _ *rest.Config) (*v1beta1.SpokeClusterCloudStatus, error) {
			deadline, hasDeadline = ctx.Deadline()
			return updating.DeepCopy(), nil
		}
		sc := providerSpoke("spoke-b")
		r := providerReconciler(GinkgoT(), sc, nil)
		start := time.Now()
		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(hasDeadline).To(BeTrue(), "a stalled hub or gateway must not hold the worker")
		Expect(deadline).To(BeTemporally("<=", start.Add(probeTimeout(sc)+time.Second)))
	})

	It("is copied when the probe fails, and kept when the gateway shows none", func() {
		answer := updating
		var readErr error
		getGatewayCloud = func(context.Context, string, *rest.Config) (*v1beta1.SpokeClusterCloudStatus, error) {
			return answer.DeepCopy(), readErr
		}
		sc := providerSpoke("spoke-b")
		r := providerReconciler(GinkgoT(), sc, errors.New("connection refused"))
		r.inventoryInterval = 0

		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		got := readSpoke(GinkgoT(), r, sc)
		Expect(got.Status.Connection).To(Equal(v1beta1.ConnectionStateDisconnected))
		Expect(got.Status.Cloud).NotTo(BeNil())
		Expect(got.Status.Cloud.Phase).To(Equal(v1beta1.SpokeCloudPhaseUpdating))

		answer = nil
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(readSpoke(GinkgoT(), r, sc).Status.Cloud).NotTo(BeNil(), "no cloud status shown keeps the last one")

		readErr = errors.New("forbidden")
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(readSpoke(GinkgoT(), r, sc).Status.Cloud).NotTo(BeNil(), "a failed read keeps the last one")
	})

	It("is dropped and read again on a spec change", func() {
		var reads int
		answer := updating
		getGatewayCloud = func(context.Context, string, *rest.Config) (*v1beta1.SpokeClusterCloudStatus, error) {
			reads++
			return answer.DeepCopy(), nil
		}
		sc := providerSpoke("spoke-b")
		r := providerReconciler(GinkgoT(), sc, nil)
		r.inventoryInterval = time.Hour
		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())

		latest := readSpoke(GinkgoT(), r, sc)
		latest.Generation++
		Expect(r.Update(context.Background(), latest)).To(Succeed())
		answer = nil
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(reads).To(Equal(2), "a spec change reads at once, inside the interval")
		Expect(readSpoke(GinkgoT(), r, sc).Status.Cloud).To(BeNil(),
			"the cloud status of the previous spec is not kept")
	})

	It("is dropped on a spec change even when the pass stops before the probe", func() {
		var reads int
		answer := updating
		getGatewayCloud = func(context.Context, string, *rest.Config) (*v1beta1.SpokeClusterCloudStatus, error) {
			reads++
			return answer.DeepCopy(), nil
		}
		sc := providerSpoke("spoke-b")
		r := providerReconciler(GinkgoT(), sc, nil)
		r.inventoryInterval = time.Hour
		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(readSpoke(GinkgoT(), r, sc).Status.Cloud).NotTo(BeNil())

		// The new spec reads its config from a ConfigMap that does not exist yet, so the
		// pass ends before the probe and before syncCloud.
		latest := readSpoke(GinkgoT(), r, sc)
		latest.Generation++
		latest.Spec.Credential.CredentialProvider.ConfigFrom = []v1beta1.ConfigSource{
			{ConfigMapRef: &v1beta1.ConfigKeyRef{Name: "account", Key: "config"}},
		}
		Expect(r.Update(context.Background(), latest)).To(Succeed())
		answer = nil
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		got := readSpoke(GinkgoT(), r, sc)
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))
		Expect(got.Status.Cloud).To(BeNil(), "the cloud status of the previous spec is not kept")
		Expect(reads).To(Equal(1))

		// Once the config resolves, the cloud status is read at once, inside the interval.
		Expect(r.Create(context.Background(), accountConfigMap(sc.Namespace, "us-east-1"))).To(Succeed())
		_, err = reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(reads).To(Equal(2))
		Expect(readSpoke(GinkgoT(), r, sc).Status.Cloud).To(BeNil())
	})

	It("is not set for a kubeconfig spoke", func() {
		getGatewayCloud = func(context.Context, string, *rest.Config) (*v1beta1.SpokeClusterCloudStatus, error) {
			Fail("a kubeconfig spoke must not read the cloud status")
			return nil, nil
		}
		sc := connectableSpoke("spoke-kube")
		sc.Status.Cloud = updating.DeepCopy()
		r := connectedReconciler(GinkgoT(), sc)
		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		Expect(readSpoke(GinkgoT(), r, sc).Status.Cloud).To(BeNil())
	})

	It("forgets the read time on delete", func() {
		sc := providerSpoke("spoke-b")
		r := providerReconciler(GinkgoT(), sc, nil)
		r.inventoryInterval = time.Hour
		_, err := reconcileOnce(GinkgoT(), r, sc)
		Expect(err).NotTo(HaveOccurred())
		_, ok := r.cloudReadAt.Load(client.ObjectKeyFromObject(sc))
		Expect(ok).To(BeTrue())
		latest := readSpoke(GinkgoT(), r, sc)
		_, err = r.reconcileDelete(context.Background(), latest)
		Expect(err).NotTo(HaveOccurred())
		_, ok = r.cloudReadAt.Load(client.ObjectKeyFromObject(sc))
		Expect(ok).To(BeFalse())
	})
})
