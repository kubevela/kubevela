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

package chart_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	gatewayDeploy     = "kubevela-cluster-gateway"
	velaCoreDeploy    = "kubevela-vela-core"
	gatewayTLSSecret  = "kubevela-vela-core-cluster-gateway-tls-v2"
	gatewayAPIService = "v1alpha1.cluster.core.oam.dev"
	gatewayCertDir    = "/var/run/cluster-gateway/serving-cert"
	gatewayRole       = "kubevela-vela-core:cluster-gateway"
	certManagerOn     = "multicluster.clusterGateway.secureTLS.certManager.enabled=true"
	selfManagedOn     = "multicluster.clusterGateway.manageServingCert=true"
)

var readSecrets = rule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch"}}

// expectNoSelfManagedCert checks that cluster-gateway gets none of the flags, the Secret or the
// RBAC that it needs only to manage its own serving cert.
func expectNoSelfManagedCert(objs []object) {
	GinkgoHelper()
	args := podSpecOf(get(objs, "Deployment", ns, gatewayDeploy)).Containers[0].Args
	Expect(hasArgPrefix(args, "--cluster-gateway-tls-secret")).To(BeFalse(), "%v", args)
	Expect(hasArgPrefix(args, "--cluster-gateway-service")).To(BeFalse(), "%v", args)
	Expect(hasArgPrefix(args, "--cluster-gateway-cert-dir")).To(BeFalse(), "%v", args)
	Expect(find(objs, "Secret", ns, gatewayTLSSecret)).To(BeNil())
	Expect(rulesFor(get(objs, "Role", ns, gatewayRole), "secrets")).To(ConsistOf(readSecrets))
	Expect(rulesFor(get(objs, "ClusterRole", "", gatewayRole), "apiservices")).To(BeEmpty())
}

func readinessProbeOf(deploy object) map[string]interface{} {
	var d struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						ReadinessProbe map[string]interface{} `json:"readinessProbe"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	convert(deploy, &d)
	return d.Spec.Template.Spec.Containers[0].ReadinessProbe
}

var _ = Describe("cluster-gateway serving cert", func() {
	It("is issued by vela-core by default and mounted from its Secret, so a released cluster-gateway runs", func() {
		objs := objects("kubevela")
		expectNoSelfManagedCert(objs)
		spec := podSpecOf(get(objs, "Deployment", ns, gatewayDeploy))
		Expect(spec.Containers[0].Args).To(ContainElements(
			"--tls-cert-file=/etc/k8s-cluster-gateway-certs/tls.crt",
			"--tls-private-key-file=/etc/k8s-cluster-gateway-certs/tls.key",
		))
		var found bool
		for _, v := range spec.Volumes {
			if v.Secret != nil && v.Secret.SecretName == gatewayTLSSecret {
				found = true
				Expect(v.Secret.Items).To(ConsistOf(keyPath{Key: "tls.crt", Path: "tls.crt"}, keyPath{Key: "tls.key", Path: "tls.key"}))
			}
		}
		Expect(found).To(BeTrue(), "the gateway TLS Secret is not mounted")
	})

	Describe("with manageServingCert", func() {
		It("is managed by cluster-gateway itself, in a certificate directory on an emptyDir", func() {
			spec := podSpecOf(get(objects("kubevela", selfManagedOn), "Deployment", ns, gatewayDeploy))
			args := spec.Containers[0].Args
			Expect(args).To(ContainElements(
				"--cluster-gateway-tls-secret="+ns+"/"+gatewayTLSSecret,
				"--cluster-gateway-service="+ns+"/kubevela-cluster-gateway-service",
				"--cluster-gateway-cert-dir="+gatewayCertDir,
			))
			Expect(hasArgPrefix(args, "--tls-cert-file")).To(BeFalse())
			Expect(spec.Containers[0].VolumeMounts).To(ContainElement(HaveField("MountPath", gatewayCertDir)))
			for _, m := range spec.Containers[0].VolumeMounts {
				if m.MountPath == gatewayCertDir {
					Expect(spec.Volumes).To(ContainElement(And(HaveField("Name", m.Name), HaveField("EmptyDir", Not(BeNil())))))
				}
			}
			for _, v := range spec.Volumes {
				Expect(v.Secret).To(BeNil(), "cluster-gateway mounts no Secret when it manages its own cert")
			}
		})

		It("may get and update only its own TLS Secret and its APIService, and may not create Secrets", func() {
			objs := objects("kubevela", selfManagedOn)
			Expect(rulesFor(get(objs, "Role", ns, gatewayRole), "secrets")).To(ConsistOf(
				readSecrets,
				rule{APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{gatewayTLSSecret}, Verbs: []string{"get", "update"}},
			))
			Expect(rulesFor(get(objs, "ClusterRole", "", gatewayRole), "apiservices")).To(ConsistOf(
				rule{APIGroups: []string{"apiregistration.k8s.io"}, Resources: []string{"apiservices"}, ResourceNames: []string{gatewayAPIService}, Verbs: []string{"get", "update"}},
			))
		})

		It("finds its TLS Secret created empty by the chart and kept on upgrade and uninstall", func() {
			secret := get(objects("kubevela", selfManagedOn), "Secret", ns, gatewayTLSSecret)
			Expect(secret).To(HaveKeyWithValue("type", "Opaque"))
			Expect(secret).NotTo(HaveKey("data"))
			Expect(secret["metadata"]).To(HaveKeyWithValue("annotations", HaveKeyWithValue("helm.sh/resource-policy", "keep")))
		})

		DescribeTable("refuses values it cannot work with",
			func(message string, sets ...string) {
				out, err := render("kubevela", append(sets, selfManagedOn)...)
				Expect(err).To(HaveOccurred())
				Expect(out).To(ContainSubstring(message))
			},
			Entry("cert-manager on as well", "Only one of cert-manager and cluster-gateway", certManagerOn),
			Entry("secure TLS off", "secureTLS.enabled is false", "multicluster.clusterGateway.secureTLS.enabled=false"),
			Entry("multicluster off", "multicluster.enabled is false", "multicluster.enabled=false"),
		)
	})

	// Every mode, also the released gateway image of the default mode, serves HTTPS on its
	// port and answers /readyz without credentials. /readyz turns ready only after the
	// post-start hooks, which sync the cluster Secret cache, so a rollout never swaps in a
	// gateway that does not know the clusters yet.
	DescribeTable("is Ready only once it serves /readyz over HTTPS",
		func(port int, sets ...string) {
			var probe struct {
				HTTPGet struct {
					Path   string      `json:"path"`
					Port   interface{} `json:"port"`
					Scheme string      `json:"scheme"`
				} `json:"httpGet"`
			}
			convert(readinessProbeOf(get(objects("kubevela", sets...), "Deployment", ns, gatewayDeploy)), &probe)
			Expect(probe.HTTPGet.Path).To(Equal("/readyz"))
			Expect(probe.HTTPGet.Scheme).To(Equal("HTTPS"))
			Expect(probe.HTTPGet.Port).To(BeNumerically("==", port))
		},
		Entry("vela-core issues the cert (default)", 9443),
		Entry("cluster-gateway manages the cert", 9443, selfManagedOn),
		Entry("cert-manager issues the cert", 9443, certManagerOn),
		Entry("without secure TLS, on the gateway's self-signed cert", 9443, "multicluster.clusterGateway.secureTLS.enabled=false"),
		Entry("on another port", 8443, "multicluster.clusterGateway.port=8443"),
	)

	It("is independent of the credential provider gate", func() {
		objs := objects("kubevela", "multicluster.clusterGateway.credentialProviders.enabled=true")
		expectNoSelfManagedCert(objs)
		Expect(podSpecOf(get(objs, "Deployment", ns, gatewayDeploy)).Containers[0].Args).
			To(ContainElement("--feature-gates=ClientIdentityPenetration=false,ClusterCredentialProviders=true"))
	})

	It("is left to cert-manager when cert-manager is on", func() {
		objs := objects("kubevela", certManagerOn)
		expectNoSelfManagedCert(objs)
		args := podSpecOf(get(objs, "Deployment", ns, gatewayDeploy)).Containers[0].Args
		Expect(args).To(ContainElement("--tls-cert-file=/etc/k8s-cluster-gateway-certs/tls.crt"))
	})

	It("is not set up at all without secure TLS", func() {
		expectNoSelfManagedCert(objects("kubevela", "multicluster.clusterGateway.secureTLS.enabled=false"))
	})

	DescribeTable("renders the APIService on a fresh install without a caBundle and without skipping TLS verification",
		func(sets ...string) {
			out, err := render("kubevela", sets...)
			Expect(err).NotTo(HaveOccurred(), out)
			Expect(out).NotTo(ContainSubstring("insecureSkipTLSVerify: true"))
			svc := get(objects("kubevela", sets...), "APIService", "", gatewayAPIService)
			Expect(svc["spec"]).To(HaveKeyWithValue("insecureSkipTLSVerify", false))
			Expect(svc["spec"]).NotTo(HaveKey("caBundle"))
			Expect(svc["metadata"]).To(HaveKeyWithValue("annotations", Or(BeNil(), Not(HaveKey("cert-manager.io/inject-ca-from")))))
		},
		Entry("vela-core sets it at startup"),
		Entry("cluster-gateway sets it before it serves", selfManagedOn),
	)

	It("leaves the APIService caBundle to cert-manager's cainjector when cert-manager is on", func() {
		svc := get(objects("kubevela", certManagerOn), "APIService", "", gatewayAPIService)
		Expect(svc["spec"]).To(HaveKeyWithValue("insecureSkipTLSVerify", false))
		Expect(svc["spec"]).To(HaveKeyWithValue("caBundle", "Cg=="))
		Expect(svc["metadata"]).To(HaveKeyWithValue("annotations",
			HaveKeyWithValue("cert-manager.io/inject-ca-from", ns+"/"+gatewayTLSSecret)))
	})

	It("rolls out without a gap: a new pod is Ready before the old one goes", func() {
		var d struct {
			Spec struct {
				Strategy struct {
					RollingUpdate struct {
						MaxSurge       int `json:"maxSurge"`
						MaxUnavailable int `json:"maxUnavailable"`
					} `json:"rollingUpdate"`
				} `json:"strategy"`
			} `json:"spec"`
		}
		convert(get(objects("kubevela"), "Deployment", ns, gatewayDeploy), &d)
		Expect(d.Spec.Strategy.RollingUpdate.MaxSurge).To(Equal(1))
		Expect(d.Spec.Strategy.RollingUpdate.MaxUnavailable).To(BeZero())
	})
})
