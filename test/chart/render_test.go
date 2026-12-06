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
	ns        = "vela-system"
	gatewaySA = "kubevela-cluster-gateway"
	coreSA    = "kubevela-vela-core-cluster-core"
	gateOn    = "featureGates.enableClusterInfrastructure=true"
)

var _ = Describe("vela-cluster-core", func() {
	It("renders no cluster-core object with the gate off", func() {
		objs := objects("kubevela")
		for _, o := range objs {
			Expect(o.meta("name")).NotTo(ContainSubstring("cluster-core"), "%s %s rendered with the gate off", o.kind(), o.meta("name"))
		}
	})

	It("renders the controller, its ServiceAccount and its RBAC with the gate on", func() {
		objs := objects("kubevela", gateOn)
		Expect(podServiceAccount(get(objs, "Deployment", ns, "kubevela-vela-core-cluster-core"))).To(Equal(coreSA))
		get(objs, "ServiceAccount", ns, coreSA)
		get(objs, "ClusterRole", "", "kubevela-vela-core:cluster-core")
		get(objs, "Role", ns, "kubevela-vela-core:cluster-core")
		get(objs, "ValidatingAdmissionPolicy", "", "kubevela-vela-core-cluster-core-secret-write")
	})

	It("creates its own ServiceAccount even when serviceAccount.create is false", func() {
		objs := objects("kubevela", gateOn, "serviceAccount.create=false")
		get(objs, "ServiceAccount", ns, coreSA)
		Expect(podServiceAccount(get(objs, "Deployment", ns, "kubevela-vela-core-cluster-core"))).To(Equal(coreSA))
	})

	It("may watch ConfigMaps and get Secrets cluster-wide, but never list or watch Secrets cluster-wide", func() {
		cr := get(objects("kubevela", gateOn), "ClusterRole", "", "kubevela-vela-core:cluster-core")
		Expect(rulesFor(cr, "configmaps")).To(ConsistOf(rule{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get", "list", "watch"}}))
		Expect(rulesFor(cr, "secrets")).To(ConsistOf(rule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}}))
	})

	It("gets Secrets only in the allowlisted namespaces when kubeconfigSecretNamespaces is set", func() {
		objs := objects("kubevela", gateOn, "clusterCore.kubeconfigSecretNamespaces={team-a}")
		Expect(rulesFor(get(objs, "ClusterRole", "", "kubevela-vela-core:cluster-core"), "secrets")).To(BeEmpty())
		Expect(rulesFor(get(objs, "Role", "team-a", "kubevela-vela-core:cluster-core-kubeconfig-read"), "secrets")).To(ConsistOf(
			rule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}}))
	})

	It("fails to render when multicluster is off", func() {
		out, err := render("kubevela", gateOn, "multicluster.enabled=false")
		Expect(err).To(HaveOccurred())
		Expect(out).To(ContainSubstring("featureGates.enableClusterInfrastructure is true but multicluster.enabled is false"))
	})

	It("fails to render when the removed clusterCore.aws.serviceAccountRoleArn is still set", func() {
		out, err := render("kubevela", gateOn, "clusterCore.aws.serviceAccountRoleArn=arn:aws:iam::111111111111:role/vela-hub")
		Expect(err).To(HaveOccurred())
		Expect(out).To(ContainSubstring("clusterCore.aws.serviceAccountRoleArn is no longer used"))
	})
})

var _ = Describe("cluster-gateway", func() {
	It("runs under its own ServiceAccount, whatever the release name", func() {
		for _, release := range []string{"kubevela", "vela"} {
			objs := objects(release)
			get(objs, "ServiceAccount", ns, gatewaySA)
			Expect(podServiceAccount(get(objs, "Deployment", ns, release+"-cluster-gateway"))).To(Equal(gatewaySA))
		}
	})

	It("reads Secrets in its secret namespace and writes only its own serving cert there", func() {
		objs := objects("kubevela")
		role := get(objs, "Role", ns, "kubevela-vela-core:cluster-gateway")
		Expect(rules(role)).To(ConsistOf(
			rule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch"}},
			rule{APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{"kubevela-vela-core-cluster-gateway-tls-v2"}, Verbs: []string{"get", "update"}},
		))
		binding := get(objs, "RoleBinding", ns, "kubevela-vela-core:cluster-gateway")
		Expect(roleRef(binding)).To(Equal("kubevela-vela-core:cluster-gateway"))
		Expect(subjects(binding)).To(ConsistOf(subject{Kind: "ServiceAccount", Name: gatewaySA, Namespace: ns}))
	})

	It("may create a token for itself only, with credential providers on", func() {
		role := get(objects("kubevela", "multicluster.clusterGateway.credentialProviders.enabled=true"), "Role", ns, "kubevela-vela-core:cluster-gateway")
		Expect(rulesFor(role, "serviceaccounts/token")).To(ConsistOf(rule{
			APIGroups: []string{""}, Resources: []string{"serviceaccounts/token"}, ResourceNames: []string{gatewaySA}, Verbs: []string{"create"},
		}))
	})

	It("keeps the aggregated API server bindings, on its own ServiceAccount", func() {
		objs := objects("kubevela")
		delegator := get(objs, "ClusterRoleBinding", "", "kubevela-vela-core:cluster-gateway:auth-delegator")
		Expect(roleRef(delegator)).To(Equal("system:auth-delegator"))
		Expect(subjects(delegator)).To(ConsistOf(subject{Kind: "ServiceAccount", Name: gatewaySA, Namespace: ns}))
		reader := get(objs, "RoleBinding", "kube-system", "kubevela-vela-core:cluster-gateway:auth-reader")
		Expect(roleRef(reader)).To(Equal("extension-apiserver-authentication-reader"))
		Expect(subjects(reader)).To(ConsistOf(subject{Kind: "ServiceAccount", Name: gatewaySA, Namespace: ns}))
		apiserver := get(objs, "ClusterRoleBinding", "", "kubevela-vela-core:cluster-gateway")
		Expect(roleRef(apiserver)).To(Equal("kubevela-vela-core:cluster-gateway"))
		Expect(subjects(apiserver)).To(ConsistOf(subject{Kind: "ServiceAccount", Name: gatewaySA, Namespace: ns}))
		Expect(rulesFor(get(objs, "ClusterRole", "", "kubevela-vela-core:cluster-gateway"), "secrets")).To(BeEmpty())
	})

	It("is not bound to any ClusterRole or Role but its own", func() {
		allowed := map[string]bool{
			"kubevela-vela-core:cluster-gateway":        true,
			"system:auth-delegator":                     true,
			"extension-apiserver-authentication-reader": true,
		}
		for _, o := range objects("kubevela", gateOn, "multicluster.clusterGateway.credentialProviders.enabled=true") {
			if o.kind() != "ClusterRoleBinding" && o.kind() != "RoleBinding" {
				continue
			}
			for _, s := range subjects(o) {
				if s.Kind == "ServiceAccount" && s.Name == gatewaySA {
					Expect(allowed).To(HaveKey(roleRef(o)), "%s %s binds the gateway ServiceAccount", o.kind(), o.meta("name"))
				}
			}
		}
	})
})
