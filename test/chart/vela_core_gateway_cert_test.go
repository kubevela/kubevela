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

const direct = "multicluster.clusterGateway.direct=true"

var _ = Describe("vela-core and the cluster-gateway serving cert", func() {
	Describe("by default", func() {
		It("issues the cluster-gateway cert and sets the APIService caBundle at startup", func() {
			for _, sets := range [][]string{nil, {direct}} {
				args := podSpecOf(get(objects("kubevela", sets...), "Deployment", ns, velaCoreDeploy)).Containers[0].Args
				Expect(args).To(ContainElements(
					"--cluster-gateway-tls-secret="+ns+"/"+gatewayTLSSecret,
					"--cluster-gateway-service="+ns+"/kubevela-cluster-gateway-service",
				), "%v", sets)
			}
		})

		It("may update only the cluster-gateway APIService", func() {
			cr := get(objects("kubevela", "authentication.enabled=true"), "ClusterRole", "", "kubevela-vela-core:manager")
			Expect(rulesFor(cr, "apiservices")).To(ConsistOf(
				rule{APIGroups: []string{"apiregistration.k8s.io"}, Resources: []string{"apiservices"}, Verbs: []string{"get", "list", "watch"}},
				rule{APIGroups: []string{"apiregistration.k8s.io"}, Resources: []string{"apiservices"}, ResourceNames: []string{gatewayAPIService}, Verbs: []string{"update"}},
			))
		})

		It("writes the CA for direct mode into a writable emptyDir, since it cannot mount a Secret it creates", func() {
			spec := podSpecOf(get(objects("kubevela", direct), "Deployment", ns, velaCoreDeploy))
			Expect(spec.Containers[0].Args).To(ContainElement("--cluster-gateway-ca-file=/cluster-gateway-tls-cert/ca"))
			var name string
			for _, m := range spec.Containers[0].VolumeMounts {
				if m.MountPath == "/cluster-gateway-tls-cert" {
					name = m.Name
					Expect(m.ReadOnly).To(BeFalse())
				}
			}
			Expect(name).NotTo(BeEmpty(), "the cluster-gateway CA directory is not mounted")
			Expect(spec.Volumes).To(ContainElement(And(HaveField("Name", name), HaveField("EmptyDir", Not(BeNil())))))
		})
	})

	DescribeTable("leaves the cert alone when another party issues it",
		func(sets ...string) {
			objs := objects("kubevela", append(sets, "authentication.enabled=true")...)
			args := podSpecOf(get(objs, "Deployment", ns, velaCoreDeploy)).Containers[0].Args
			Expect(hasArgPrefix(args, "--cluster-gateway-tls-secret")).To(BeFalse(), "%v", sets)
			Expect(hasArgPrefix(args, "--cluster-gateway-service")).To(BeFalse(), "%v", sets)
			for _, r := range rulesFor(get(objs, "ClusterRole", "", "kubevela-vela-core:manager"), "apiservices") {
				Expect(r.Verbs).NotTo(ContainElement("update"), "%v", sets)
			}
		},
		Entry("cluster-gateway", selfManagedOn),
		Entry("cert-manager", certManagerOn),
	)

	DescribeTable("mounts only the CA of the gateway Secret in direct mode when another party issues the cert",
		func(caKey string, sets ...string) {
			spec := podSpecOf(get(objects("kubevela", append(sets, direct)...), "Deployment", ns, velaCoreDeploy))
			Expect(spec.Containers[0].Args).To(ContainElement("--cluster-gateway-ca-file=/cluster-gateway-tls-cert/" + caKey))
			var found bool
			for _, v := range spec.Volumes {
				if v.Secret != nil && v.Secret.SecretName == gatewayTLSSecret {
					found = true
					Expect(v.Secret.Items).To(ConsistOf(keyPath{Key: caKey, Path: caKey}))
				}
			}
			Expect(found).To(BeTrue(), "the gateway Secret is not mounted")
		},
		Entry("cluster-gateway manages the cert", "ca", selfManagedOn),
		Entry("cert-manager manages the cert", "ca.crt", certManagerOn),
	)
})
