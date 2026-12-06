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
	It("does not manage the cluster-gateway cert any more", func() {
		for _, sets := range [][]string{nil, {direct}, {certManagerOn}} {
			args := podSpecOf(get(objects("kubevela", sets...), "Deployment", ns, velaCoreDeploy)).Containers[0].Args
			Expect(hasArgPrefix(args, "--cluster-gateway-tls-secret")).To(BeFalse(), "%v", sets)
			Expect(hasArgPrefix(args, "--cluster-gateway-service")).To(BeFalse(), "%v", sets)
		}
	})

	It("may no longer update APIServices", func() {
		cr := get(objects("kubevela", "authentication.enabled=true"), "ClusterRole", "", "kubevela-vela-core:manager")
		for _, r := range rulesFor(cr, "apiservices") {
			Expect(r.Verbs).NotTo(ContainElement("update"))
		}
	})

	DescribeTable("mounts only the CA of the gateway Secret in direct mode",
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
		Entry("cluster-gateway manages the cert", "ca"),
		Entry("cert-manager manages the cert", "ca.crt", certManagerOn),
	)
})
