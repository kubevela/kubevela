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
)

var readSecrets = rule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch"}}

var _ = Describe("cluster-gateway serving cert", func() {
	It("is managed by cluster-gateway itself by default, in a certificate directory on an emptyDir", func() {
		spec := podSpecOf(get(objects("kubevela"), "Deployment", ns, gatewayDeploy))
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
	})

	It("may get and update only its own TLS Secret and its APIService, and may not create Secrets", func() {
		objs := objects("kubevela")
		Expect(rulesFor(get(objs, "Role", ns, gatewayRole), "secrets")).To(ConsistOf(
			readSecrets,
			rule{APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{gatewayTLSSecret}, Verbs: []string{"get", "update"}},
		))
		Expect(rulesFor(get(objs, "ClusterRole", "", gatewayRole), "apiservices")).To(ConsistOf(
			rule{APIGroups: []string{"apiregistration.k8s.io"}, Resources: []string{"apiservices"}, ResourceNames: []string{gatewayAPIService}, Verbs: []string{"get", "update"}},
		))
	})

	It("finds its TLS Secret created empty by the chart and kept on upgrade and uninstall", func() {
		secret := get(objects("kubevela"), "Secret", ns, gatewayTLSSecret)
		Expect(secret).To(HaveKeyWithValue("type", "Opaque"))
		Expect(secret).NotTo(HaveKey("data"))
		Expect(secret["metadata"]).To(HaveKeyWithValue("annotations", HaveKeyWithValue("helm.sh/resource-policy", "keep")))
	})

	It("is left to cert-manager when cert-manager is on", func() {
		objs := objects("kubevela", certManagerOn)
		args := podSpecOf(get(objs, "Deployment", ns, gatewayDeploy)).Containers[0].Args
		Expect(hasArgPrefix(args, "--cluster-gateway-tls-secret")).To(BeFalse(), "%v", args)
		Expect(hasArgPrefix(args, "--cluster-gateway-cert-dir")).To(BeFalse(), "%v", args)
		Expect(args).To(ContainElement("--tls-cert-file=/etc/k8s-cluster-gateway-certs/tls.crt"))
		Expect(find(objs, "Secret", ns, gatewayTLSSecret)).To(BeNil())
		Expect(rulesFor(get(objs, "Role", ns, gatewayRole), "secrets")).To(ConsistOf(readSecrets))
		Expect(rulesFor(get(objs, "ClusterRole", "", gatewayRole), "apiservices")).To(BeEmpty())
	})

	It("is not set up at all without secure TLS", func() {
		objs := objects("kubevela", "multicluster.clusterGateway.secureTLS.enabled=false")
		spec := podSpecOf(get(objs, "Deployment", ns, gatewayDeploy))
		Expect(hasArgPrefix(spec.Containers[0].Args, "--cluster-gateway-tls-secret")).To(BeFalse())
		Expect(hasArgPrefix(spec.Containers[0].Args, "--cluster-gateway-cert-dir")).To(BeFalse())
		Expect(find(objs, "Secret", ns, gatewayTLSSecret)).To(BeNil())
		Expect(rulesFor(get(objs, "Role", ns, gatewayRole), "secrets")).To(ConsistOf(readSecrets))
		Expect(rulesFor(get(objs, "ClusterRole", "", gatewayRole), "apiservices")).To(BeEmpty())
	})
	It("renders the APIService without a caBundle and without skipping TLS verification", func() {
		out, err := render("kubevela")
		Expect(err).NotTo(HaveOccurred(), out)
		Expect(out).NotTo(ContainSubstring("insecureSkipTLSVerify: true"))
		svc := get(objects("kubevela"), "APIService", "", gatewayAPIService)
		Expect(svc["spec"]).To(HaveKeyWithValue("insecureSkipTLSVerify", false))
		Expect(svc["spec"]).NotTo(HaveKey("caBundle"))
		Expect(svc["metadata"]).To(HaveKeyWithValue("annotations", Or(BeNil(), Not(HaveKey("cert-manager.io/inject-ca-from")))))
	})

	It("leaves the APIService caBundle to cert-manager's cainjector when cert-manager is on", func() {
		svc := get(objects("kubevela", certManagerOn), "APIService", "", gatewayAPIService)
		Expect(svc["spec"]).To(HaveKeyWithValue("insecureSkipTLSVerify", false))
		Expect(svc["spec"]).To(HaveKeyWithValue("caBundle", "Cg=="))
		Expect(svc["metadata"]).To(HaveKeyWithValue("annotations",
			HaveKeyWithValue("cert-manager.io/inject-ca-from", ns+"/"+gatewayTLSSecret)))
	})

	It("is Ready only once it serves /readyz over HTTPS", func() {
		for _, sets := range [][]string{nil, {certManagerOn}} {
			var d struct {
				Spec struct {
					Template struct {
						Spec struct {
							Containers []struct {
								ReadinessProbe struct {
									HTTPGet struct {
										Path   string      `json:"path"`
										Port   interface{} `json:"port"`
										Scheme string      `json:"scheme"`
									} `json:"httpGet"`
								} `json:"readinessProbe"`
							} `json:"containers"`
						} `json:"spec"`
					} `json:"template"`
				} `json:"spec"`
			}
			convert(get(objects("kubevela", sets...), "Deployment", ns, gatewayDeploy), &d)
			probe := d.Spec.Template.Spec.Containers[0].ReadinessProbe.HTTPGet
			Expect(probe.Path).To(Equal("/readyz"), "%v", sets)
			Expect(probe.Scheme).To(Equal("HTTPS"), "%v", sets)
			Expect(probe.Port).To(BeNumerically("==", 9443), "%v", sets)
		}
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
