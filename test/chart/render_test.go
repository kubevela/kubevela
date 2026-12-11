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
	"strings"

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

	It("checks the credential-type label on the old Secret too, so an update cannot add it", func() {
		vap := get(objects("kubevela", gateOn), "ValidatingAdmissionPolicy", "", "kubevela-vela-core-cluster-core-secret-write")
		spec, _ := vap["spec"].(map[string]interface{})
		vars, _ := spec["variables"].([]interface{})
		var labeled string
		for _, v := range vars {
			if m, _ := v.(map[string]interface{}); m["name"] == "credentialLabeled" {
				labeled, _ = m["expression"].(string)
			}
		}
		Expect(labeled).To(ContainSubstring("oldObject.metadata.labels['cluster.core.oam.dev/cluster-credential-type']"))
		Expect(labeled).To(ContainSubstring("object.metadata.labels['cluster.core.oam.dev/cluster-credential-type']"))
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

	It("fails to render the NetworkPolicy with an empty metrics scraper selector", func() {
		out, err := render("kubevela", gateOn, "clusterCore.networkPolicy.enabled=true", "clusterCore.networkPolicy.metricsScraperLabels=null")
		Expect(err).To(HaveOccurred())
		Expect(out).To(ContainSubstring("clusterCore.networkPolicy.metricsScraperLabels must not be empty"))
		get(objects("kubevela", gateOn, "clusterCore.networkPolicy.enabled=true"), "NetworkPolicy", ns, "kubevela-vela-core-cluster-core")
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

	It("only reads Secrets in its secret namespace by default", func() {
		objs := objects("kubevela")
		role := get(objs, "Role", ns, "kubevela-vela-core:cluster-gateway")
		Expect(rules(role)).To(ConsistOf(
			rule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch"}},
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

var _ = Describe("cluster-gateway provider schedule defaults", func() {
	const providersOn = "multicluster.clusterGateway.credentialProviders.enabled=true"
	scheduleFlags := []string{"--token-refresh-interval", "--describe-interval", "--ca-retention"}
	gatewayArgs := func(sets ...string) []string {
		GinkgoHelper()
		return podSpecOf(get(objects("kubevela", sets...), "Deployment", ns, "kubevela-cluster-gateway")).Containers[0].Args
	}

	It("renders no schedule flag by default, so the gateway's own defaults apply", func() {
		for _, sets := range [][]string{nil, {providersOn}} {
			for _, flag := range scheduleFlags {
				Expect(hasArgPrefix(gatewayArgs(sets...), flag)).To(BeFalse(), "%s with %v", flag, sets)
			}
		}
	})

	It("renders each value that is set, with credential providers enabled", func() {
		Expect(gatewayArgs(providersOn,
			"multicluster.clusterGateway.credentialProviders.tokenRefreshInterval=5m",
			"multicluster.clusterGateway.credentialProviders.describeInterval=10m",
			"multicluster.clusterGateway.credentialProviders.caRetention=72h",
		)).To(ContainElements("--token-refresh-interval=5m", "--describe-interval=10m", "--ca-retention=72h"))
	})

	It("renders only the values that are set, and a CA retention of 0", func() {
		args := gatewayArgs(providersOn, "multicluster.clusterGateway.credentialProviders.caRetention=0")
		Expect(args).To(ContainElement("--ca-retention=0"))
		Expect(hasArgPrefix(args, "--token-refresh-interval")).To(BeFalse())
		Expect(hasArgPrefix(args, "--describe-interval")).To(BeFalse())
	})

	It("renders no empty flag when a key is unset, as after helm upgrade --reuse-values from an older chart", func() {
		args := gatewayArgs(providersOn,
			"multicluster.clusterGateway.credentialProviders.tokenRefreshInterval=null",
			"multicluster.clusterGateway.credentialProviders.describeInterval=null",
			"multicluster.clusterGateway.credentialProviders.caRetention=null",
		)
		for _, flag := range scheduleFlags {
			Expect(hasArgPrefix(args, flag)).To(BeFalse(), flag)
		}
	})

	It("renders none of them with credential providers off, since only a gateway with the gate knows the flags", func() {
		args := gatewayArgs(
			"multicluster.clusterGateway.credentialProviders.tokenRefreshInterval=5m",
			"multicluster.clusterGateway.credentialProviders.describeInterval=10m",
			"multicluster.clusterGateway.credentialProviders.caRetention=72h",
		)
		for _, flag := range scheduleFlags {
			Expect(hasArgPrefix(args, flag)).To(BeFalse(), flag)
		}
	})
})

var _ = Describe("cluster-gateway spoke dial policy", func() {
	const (
		denyPrivate = "clusterCore.spokeEndpoint.denyPrivate=true"
		providersOn = "multicluster.clusterGateway.credentialProviders.enabled=true"
		selfCerts   = "multicluster.clusterGateway.manageServingCert=true"
	)
	policyArgs := func(sets ...string) []string {
		GinkgoHelper()
		var out []string
		for _, a := range podSpecOf(get(objects("kubevela", sets...), "Deployment", ns, "kubevela-cluster-gateway")).Containers[0].Args {
			if strings.HasPrefix(a, "--spoke-dial-policy") {
				out = append(out, a)
			}
		}
		return out
	}

	It("renders no flag by default and with denyPrivate alone, so the default gateway image still starts", func() {
		Expect(policyArgs()).To(BeEmpty())
		Expect(policyArgs(denyPrivate)).To(BeEmpty())
		Expect(policyArgs(providersOn)).To(BeEmpty())
		Expect(policyArgs(selfCerts)).To(BeEmpty())
	})

	It("passes private when denyPrivate is on together with an opt-in feature that needs a newer gateway", func() {
		Expect(policyArgs(denyPrivate, providersOn)).To(Equal([]string{"--spoke-dial-policy=private"}))
		Expect(policyArgs(denyPrivate, selfCerts)).To(Equal([]string{"--spoke-dial-policy=private"}))
	})

	It("renders an explicit value, which wins over denyPrivate", func() {
		Expect(policyArgs("multicluster.clusterGateway.spokeDialPolicy=metadata")).To(Equal([]string{"--spoke-dial-policy=metadata"}))
		Expect(policyArgs(denyPrivate, providersOn, "multicluster.clusterGateway.spokeDialPolicy=none")).To(Equal([]string{"--spoke-dial-policy=none"}))
	})

	DescribeTable("fails the render on a value that is not a string, instead of rendering no flag",
		func(set string) {
			out, err := render("kubevela", set)
			Expect(err).To(HaveOccurred())
			Expect(out).To(ContainSubstring("spokeDialPolicy must be none, metadata or private"))
		},
		Entry("false", "multicluster.clusterGateway.spokeDialPolicy=false"),
		Entry("0", "multicluster.clusterGateway.spokeDialPolicy=0"),
	)

	It("fails the render on an unknown value", func() {
		out, err := render("kubevela", "multicluster.clusterGateway.spokeDialPolicy=strict")
		Expect(err).To(HaveOccurred())
		Expect(out).To(ContainSubstring("spokeDialPolicy must be none, metadata or private"))
	})
})

var _ = Describe("vela-core and vela-cluster-core pod selection", func() {
	const clusterInfraOn = "featureGates.enableClusterInfrastructure=true"
	matches := func(selector, labels map[string]interface{}) bool {
		for k, v := range selector {
			if labels[k] != v {
				return false
			}
		}
		return true
	}
	podLabels := func(deploy object) map[string]interface{} {
		var d struct {
			Spec struct {
				Selector struct {
					MatchLabels map[string]interface{} `json:"matchLabels"`
				} `json:"selector"`
				Template struct {
					Metadata struct {
						Labels map[string]interface{} `json:"labels"`
					} `json:"metadata"`
				} `json:"template"`
			} `json:"spec"`
		}
		convert(deploy, &d)
		return d.Spec.Template.Metadata.Labels
	}
	selectorOf := func(o object) map[string]interface{} {
		var s struct {
			Spec struct {
				Selector map[string]interface{} `json:"selector"`
			} `json:"spec"`
		}
		convert(o, &s)
		if m, ok := s.Spec.Selector["matchLabels"].(map[string]interface{}); ok {
			return m
		}
		return s.Spec.Selector
	}

	It("selects vela-core pods by the release labels alone, so the pods of an older release still serve the webhook during an upgrade", func() {
		objs := objects("kubevela", clusterInfraOn)
		want := map[string]interface{}{"app.kubernetes.io/name": "vela-core", "app.kubernetes.io/instance": "kubevela"}
		Expect(selectorOf(get(objs, "Service", ns, "vela-core-webhook"))).To(Equal(want))
		Expect(selectorOf(get(objs, "Deployment", ns, "kubevela-vela-core"))).To(Equal(want))
		Expect(matches(want, podLabels(get(objs, "Deployment", ns, "kubevela-vela-core")))).To(BeTrue(),
			"the vela-core pods must carry the labels the webhook Service selects")
	})

	// deploymentOf returns the Deployment whose metadata carries controller.oam.dev/name=controller.
	deploymentOf := func(objs []object, controller string) object {
		GinkgoHelper()
		for _, o := range objs {
			if o.kind() != "Deployment" {
				continue
			}
			var m struct {
				Metadata struct {
					Labels map[string]interface{} `json:"labels"`
				} `json:"metadata"`
			}
			convert(o, &m)
			if m.Metadata.Labels["controller.oam.dev/name"] == controller {
				return o
			}
		}
		Fail("no Deployment for " + controller)
		return nil
	}

	DescribeTable("keeps the vela-core and vela-cluster-core selectors apart for any nameOverride",
		func(nameOverride string) {
			sets := []string{clusterInfraOn}
			if nameOverride != "" {
				sets = append(sets, "nameOverride="+nameOverride)
			}
			objs := objects("kubevela", sets...)
			corePods := podLabels(deploymentOf(objs, "vela-core"))
			clusterCorePods := podLabels(deploymentOf(objs, "vela-cluster-core"))

			Expect(corePods["app.kubernetes.io/name"]).NotTo(Equal(clusterCorePods["app.kubernetes.io/name"]))
			name, _ := clusterCorePods["app.kubernetes.io/name"].(string)
			Expect(len(name)).To(BeNumerically("<=", 63), name)
			Expect(name).To(HaveSuffix("-cluster-core"))
			Expect(matches(selectorOf(deploymentOf(objs, "vela-core")), corePods)).To(BeTrue())
			Expect(matches(selectorOf(deploymentOf(objs, "vela-cluster-core")), clusterCorePods)).To(BeTrue())
			// No Deployment, Service or PodDisruptionBudget of the chart may select both kinds of pod.
			for _, o := range objs {
				switch o.kind() {
				case "Deployment", "Service", "PodDisruptionBudget":
				default:
					continue
				}
				sel := selectorOf(o)
				if len(sel) == 0 {
					continue
				}
				Expect(matches(sel, corePods) && matches(sel, clusterCorePods)).To(BeFalse(),
					"%s %s selects both vela-core and vela-cluster-core pods", o.kind(), o.meta("name"))
			}
		},
		Entry("the default name", ""),
		Entry("a short name", "vela"),
		Entry("a 60-character name", strings.Repeat("c", 60)),
		Entry("a 63-character name ending in -cluster-core", strings.Repeat("a", 50)+"-cluster-core"),
		Entry("a 62-character name ending in -cluster-core", strings.Repeat("b", 49)+"-cluster-core"),
		Entry("a longer name whose first 63 characters end in -cluster-core", strings.Repeat("d", 50)+"-cluster-core-extra"),
		Entry("a name of only -cluster-core repeats", strings.TrimPrefix(strings.Repeat("-cluster-core", 5), "-")+"x"),
	)

	It("never selects a vela-cluster-core pod for vela-core, nor a vela-core pod for vela-cluster-core", func() {
		objs := objects("kubevela", clusterInfraOn)
		core := get(objs, "Deployment", ns, "kubevela-vela-core")
		clusterCore := get(objs, "Deployment", ns, "kubevela-vela-core-cluster-core")
		for _, sel := range []object{core, get(objs, "Service", ns, "vela-core-webhook")} {
			Expect(matches(selectorOf(sel), podLabels(clusterCore))).To(BeFalse(), "%s %s selects vela-cluster-core pods", sel.kind(), sel.meta("name"))
		}
		for _, sel := range []object{clusterCore, get(objs, "Service", ns, "kubevela-vela-core-cluster-core-webhook"),
			get(objs, "PodDisruptionBudget", ns, "kubevela-vela-core-cluster-core")} {
			Expect(matches(selectorOf(sel), podLabels(core))).To(BeFalse(), "%s %s selects vela-core pods", sel.kind(), sel.meta("name"))
			Expect(matches(selectorOf(sel), podLabels(clusterCore))).To(BeTrue(), "%s %s misses vela-cluster-core pods", sel.kind(), sel.meta("name"))
		}
	})
})
