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
	coreDeploy     = "kubevela-vela-core-cluster-core"
	coreWebhookCfg = "kubevela-vela-core-cluster-core-admission"
)

type podSpec struct {
	Containers []struct {
		Args         []string `json:"args"`
		VolumeMounts []struct {
			Name      string `json:"name"`
			MountPath string `json:"mountPath"`
			ReadOnly  bool   `json:"readOnly"`
		} `json:"volumeMounts"`
	} `json:"containers"`
	Volumes []struct {
		Name     string                 `json:"name"`
		EmptyDir map[string]interface{} `json:"emptyDir"`
		Secret   *struct {
			SecretName string    `json:"secretName"`
			Items      []keyPath `json:"items"`
		} `json:"secret"`
	} `json:"volumes"`
}

type keyPath struct {
	Key  string `json:"key"`
	Path string `json:"path"`
}

func podSpecOf(deploy object) podSpec {
	var d struct {
		Spec struct {
			Template struct {
				Spec podSpec `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	convert(deploy, &d)
	return d.Spec.Template.Spec
}

type webhookEntry struct {
	FailurePolicy string `json:"failurePolicy"`
	ClientConfig  struct {
		CABundle string `json:"caBundle"`
	} `json:"clientConfig"`
}

func webhooksOf(o object) []webhookEntry {
	var ws []webhookEntry
	convert(o["webhooks"], &ws)
	return ws
}

func hasArgPrefix(args []string, prefix string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}

var _ = Describe("vela-cluster-core webhook serving cert", func() {
	It("is managed by vela-cluster-core itself by default, as vela-core manages its own", func() {
		objs := objects("kubevela", gateOn)
		spec := podSpecOf(get(objs, "Deployment", ns, coreDeploy))
		Expect(spec.Containers[0].Args).To(ContainElements(
			"--webhook-tls-secret=vela-system/"+coreWebhookCfg,
			"--webhook-configuration="+coreWebhookCfg,
			"--webhook-failure-policy=Fail",
		))
		found := false
		for _, v := range spec.Volumes {
			if v.Name == "tls-cert-vol" {
				found = true
				Expect(v.EmptyDir).NotTo(BeNil(), "it cannot mount a Secret it creates itself")
				Expect(v.Secret).To(BeNil())
			}
		}
		Expect(found).To(BeTrue(), "the tls-cert-vol volume is not rendered")
		for _, kind := range []string{"MutatingWebhookConfiguration", "ValidatingWebhookConfiguration"} {
			for _, w := range webhooksOf(get(objs, kind, "", coreWebhookCfg)) {
				Expect(w.ClientConfig.CABundle).To(BeEmpty(), "%s: no placeholder caBundle, vela-cluster-core sets it", kind)
				Expect(w.FailurePolicy).To(Equal("Ignore"), "%s: Ignore until the webhook server serves", kind)
			}
		}
	})

	It("renders no certificate hook Job or the ServiceAccount those Jobs ran as", func() {
		for _, o := range objects("kubevela", gateOn) {
			if o.kind() == "Job" || o.kind() == "ServiceAccount" {
				Expect(o.meta("name")).NotTo(ContainSubstring("admission"), "%s %s rendered", o.kind(), o.meta("name"))
			}
		}
	})

	It("may update only its own webhook configurations", func() {
		cr := get(objects("kubevela", gateOn), "ClusterRole", "", "kubevela-vela-core:cluster-core")
		Expect(rulesFor(cr, "validatingwebhookconfigurations")).To(ConsistOf(rule{
			APIGroups:     []string{"admissionregistration.k8s.io"},
			Resources:     []string{"mutatingwebhookconfigurations", "validatingwebhookconfigurations"},
			ResourceNames: []string{coreWebhookCfg},
			Verbs:         []string{"get", "update"},
		}))
	})

	It("lets the secret-write policy admit its own serving cert, but not other TLS Secrets", func() {
		vap := get(objects("kubevela", gateOn), "ValidatingAdmissionPolicy", "", "kubevela-vela-core-cluster-core-secret-write")
		var spec struct {
			Spec struct {
				Variables []struct {
					Name       string `json:"name"`
					Expression string `json:"expression"`
				} `json:"variables"`
				Validations []struct {
					Expression string `json:"expression"`
				} `json:"validations"`
			} `json:"spec"`
		}
		convert(vap, &spec)
		var own string
		for _, v := range spec.Spec.Variables {
			if v.Name == "ownWebhookCert" {
				own = v.Expression
			}
		}
		Expect(own).To(ContainSubstring(`"` + coreWebhookCfg + `"`))
		Expect(own).To(ContainSubstring(`request.operation != 'DELETE'`))
		Expect(spec.Spec.Validations[0].Expression).To(HavePrefix("variables.ownWebhookCert ||"))
		Expect(spec.Spec.Validations[1].Expression).To(ContainSubstring(`"kubevela-vela-core-admission"`))
		Expect(spec.Spec.Validations[1].Expression).To(ContainSubstring(`"kubevela-vela-core-cluster-gateway-tls-v2"`))
		Expect(spec.Spec.Validations[1].Expression).NotTo(ContainSubstring(`"` + coreWebhookCfg + `"`))
	})

	It("mounts the cert-manager Secret and keeps the policy closed with cert-manager", func() {
		objs := objects("kubevela", gateOn, "admissionWebhooks.certManager.enabled=true")
		get(objs, "Certificate", ns, coreWebhookCfg)
		spec := podSpecOf(get(objs, "Deployment", ns, coreDeploy))
		Expect(hasArgPrefix(spec.Containers[0].Args, "--webhook-tls-secret")).To(BeFalse())
		found := false
		for _, v := range spec.Volumes {
			if v.Name == "tls-cert-vol" {
				found = true
				Expect(v.Secret).NotTo(BeNil())
				Expect(v.Secret.SecretName).To(Equal(coreWebhookCfg))
			}
		}
		Expect(found).To(BeTrue(), "the tls-cert-vol volume is not rendered")
		for _, w := range webhooksOf(get(objs, "ValidatingWebhookConfiguration", "", coreWebhookCfg)) {
			Expect(w.FailurePolicy).To(Equal("Fail"))
		}
		cr := get(objs, "ClusterRole", "", "kubevela-vela-core:cluster-core")
		Expect(rulesFor(cr, "validatingwebhookconfigurations")).To(BeEmpty())
		vap := get(objs, "ValidatingAdmissionPolicy", "", "kubevela-vela-core-cluster-core-secret-write")
		Expect(vap["spec"]).NotTo(HaveKeyWithValue("variables", ContainElement(HaveKeyWithValue("name", "ownWebhookCert"))))
	})

	It("leaves the cert to the user with patch.enabled=false", func() {
		objs := objects("kubevela", gateOn, "admissionWebhooks.patch.enabled=false")
		spec := podSpecOf(get(objs, "Deployment", ns, coreDeploy))
		Expect(hasArgPrefix(spec.Containers[0].Args, "--webhook-tls-secret")).To(BeFalse())
		for _, w := range webhooksOf(get(objs, "ValidatingWebhookConfiguration", "", coreWebhookCfg)) {
			Expect(w.ClientConfig.CABundle).To(Equal("Cg=="))
			Expect(w.FailurePolicy).To(Equal("Fail"))
		}
	})
})
