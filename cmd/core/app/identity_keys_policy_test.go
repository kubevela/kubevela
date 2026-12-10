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

package app

import (
	"context"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/chartutil"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// The chart's policy for the identity keys, applied to an API server: only vela-core's
// ServiceAccount creates, updates or deletes the keys ConfigMap, and other ConfigMaps are left
// alone.
var _ = Describe("The chart's policy for the identity keys, on an API server", Ordered, func() {
	const (
		namespace = "vela-system"
		velaCore  = "system:serviceaccount:vela-system:kubevela-vela-core"
	)
	ctx := context.Background()
	var admin client.Client

	// as is a client acting as username. The group gets it past RBAC, so that only the policy
	// decides.
	as := func(username string) client.Client {
		cfg := rest.CopyConfig(testConfig)
		cfg.Impersonate = rest.ImpersonationConfig{UserName: username, Groups: []string{"system:masters"}}
		c, err := client.New(cfg, client.Options{})
		Expect(err).NotTo(HaveOccurred())
		return c
	}
	keys := func(name string) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Data: map[string]string{"k": "v"}}
	}
	// denied reports whether err is the policy's own refusal, not some other rejection.
	denied := func(err error) bool {
		return (apierrors.IsInvalid(err) || apierrors.IsForbidden(err)) &&
			strings.Contains(err.Error(), "only vela-core's ServiceAccount writes or deletes the keys that identity signatures are verified with")
	}

	BeforeAll(func() {
		var err error
		admin, err = client.New(testConfig, client.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(client.IgnoreAlreadyExists(admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))).To(Succeed())

		rendered, err := renderFor(map[string]interface{}{"authentication": map[string]interface{}{"enabled": true}},
			append(chartutil.VersionSet{admissionPolicyAPI}, chartutil.DefaultVersionSet...))
		Expect(err).NotTo(HaveOccurred())
		for _, doc := range strings.Split(rendered["vela-core/templates/identity-keys-policy.yaml"], "\n---\n") {
			obj := &unstructured.Unstructured{}
			Expect(yaml.Unmarshal([]byte(doc), &obj.Object)).To(Succeed())
			Expect(admin.Create(ctx, obj)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(admin.Delete(ctx, obj))).To(Succeed()) })
		}
		// The policy takes effect once the API server has loaded it.
		Eventually(func() bool {
			err := as("mallory").Create(ctx, keys("vela-core-identity-keys"))
			if err == nil {
				Expect(admin.Delete(ctx, keys("vela-core-identity-keys"))).To(Succeed())
			}
			return denied(err)
		}).WithTimeout(30 * time.Second).Should(BeTrue())
	})

	It("lets vela-core create, update and delete the keys", func() {
		cm := keys("vela-core-identity-keys")
		Expect(as(velaCore).Create(ctx, cm)).To(Succeed())
		cm.Data["k"] = "w"
		Expect(as(velaCore).Update(ctx, cm)).To(Succeed())
		Expect(as(velaCore).Delete(ctx, cm)).To(Succeed())
	})

	It("refuses anyone else an update or a delete of the keys", func() {
		cm := keys("vela-core-identity-keys")
		Expect(as(velaCore).Create(ctx, cm)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(as(velaCore).Delete(ctx, keys("vela-core-identity-keys")))).To(Succeed())
		})

		cm.Data["k"] = "forged"
		Expect(denied(as("mallory").Update(ctx, cm))).To(BeTrue())
		Expect(denied(as("mallory").Delete(ctx, keys("vela-core-identity-keys")))).To(BeTrue())
	})

	It("leaves every other ConfigMap of the namespace alone", func() {
		other := keys("other")
		Expect(as("mallory").Create(ctx, other)).To(Succeed())
		other.Data["k"] = "w"
		Expect(as("mallory").Update(ctx, other)).To(Succeed())
		Expect(as("mallory").Delete(ctx, other)).To(Succeed())
	})
})
