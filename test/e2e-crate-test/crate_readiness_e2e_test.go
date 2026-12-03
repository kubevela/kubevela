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

package controllers_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
)

const (
	readinessGateCrateName    = "readiness-gate"
	readinessGateRegistryName = "readiness-gate-oci"
	readinessGateFixture      = "test/e2e-crate-test/testdata/crate/readiness-gate"
	readinessGateOwnedApp     = "crate-" + readinessGateCrateName
	readinessGateDeployApp    = "crate-" + readinessGateCrateName + "-deploy"
)

// The readiness-gate crate has two lines, each with a Deployment in its
// auxiliary tier that never becomes available. v1's is checked, so v1's
// definition never installs; v2's is marked +kstatus=exclude, so v2's does.
// The Deployments are runtime objects and the definitions are hub, so each
// line's definitions wait in a deploy step of their own for that line's
// runtime step, not for the other line.
// Serial because its crate registry is cluster-wide, and scenario 1 resolves
// the sole configured one.
var _ = Describe("Crate auxiliary readiness", Serial, Ordered, func() {
	var (
		ctx      context.Context
		repoRoot string
	)

	BeforeAll(func() {
		ctx = context.Background()
		repoRoot = cratePublishRepoRoot()

		registryNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: randomNamespaceName("readiness-registry")}}
		Expect(k8sClient.Create(ctx, registryNS)).Should(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, registryNS, client.PropagationPolicy(metav1.DeletePropagationForeground)))).Should(Succeed())
		})
		Expect(createOCIRegistry(ctx, k8sClient, registryNS.Name)).Should(Succeed())
		waitForOCIRegistryDeploymentAvailable(ctx, registryNS.Name)
		registryURL := crateE2ERegistryURL(ctx, registryNS.Name)
		registryBase, err := registryHTTPBase(registryURL)
		Expect(err).ShouldNot(HaveOccurred())
		waitForOCIRegistryReachable(registryBase + "/v2/")

		runVelaCommandSucceed(repoRoot, "crate", "registry", "add", readinessGateRegistryName, registryURL, "--type", "oci")
		DeferCleanup(func() { _, _ = runVelaCommand(repoRoot, "crate", "registry", "delete", readinessGateRegistryName) })
		runVelaCommandSucceed(repoRoot, "crate", "publish", readinessGateFixture, "--registry", readinessGateRegistryName)
	})

	AfterAll(func() {
		_ = k8sClient.Delete(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: readinessGateDeployApp, Namespace: veltypes.DefaultKubeVelaNS}})
		Eventually(func(g Gomega) {
			err := k8sClient.Get(ctx, k8stypes.NamespacedName{Name: readinessGateOwnedApp, Namespace: veltypes.DefaultKubeVelaNS}, &v1beta1.Application{})
			g.Expect(k8serrors.IsNotFound(err)).Should(BeTrue())
		}, 90*time.Second, 3*time.Second).Should(Succeed())
	})

	It("reports the unready tier when the deploy times out", func() {
		out, err := runVelaCommand(repoRoot, "crate", "deploy", readinessGateCrateName,
			"--registry", readinessGateRegistryName, "--timeout", "45s")
		Expect(err).Should(HaveOccurred(), out)
		Expect(out).Should(ContainSubstring(`tier "readiness-gate-v1-aux" is not ready`))
	})

	It("holds back the definitions of a line whose auxiliary object is not ready", func() {
		Consistently(func(g Gomega) {
			err := k8sClient.Get(ctx, k8stypes.NamespacedName{Name: "readiness-gate-v1-gated", Namespace: veltypes.DefaultKubeVelaNS}, &v1beta1.ComponentDefinition{})
			g.Expect(k8serrors.IsNotFound(err)).Should(BeTrue())
		}, 15*time.Second, 3*time.Second).Should(Succeed())
	})

	It("installs the definitions of a line whose unready object is marked +kstatus=exclude", func() {
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: "readiness-gate-v2-gated", Namespace: veltypes.DefaultKubeVelaNS}, &v1beta1.ComponentDefinition{})).Should(Succeed())
		}, 60*time.Second, 3*time.Second).Should(Succeed())
	})

	It("leaves the crate's Application Ready=False, naming the unready tier", func() {
		Eventually(func(g Gomega) {
			var owned v1beta1.Application
			g.Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: readinessGateOwnedApp, Namespace: veltypes.DefaultKubeVelaNS}, &owned)).Should(Succeed())
			ready := owned.Status.GetCondition(condition.TypeReady)
			g.Expect(ready.Status).Should(Equal(corev1.ConditionFalse))
			g.Expect(ready.Message).Should(HavePrefix("readiness-gate-v1-aux: "))
		}, 60*time.Second, 3*time.Second).Should(Succeed())
	})

	It("gives each line's definitions a step after that line's runtime step only", func() {
		var owned v1beta1.Application
		Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: readinessGateOwnedApp, Namespace: veltypes.DefaultKubeVelaNS}, &owned)).Should(Succeed())
		Expect(owned.Spec.Workflow).ShouldNot(BeNil())
		Expect(owned.Spec.Workflow.Mode).ShouldNot(BeNil())
		Expect(string(owned.Spec.Workflow.Mode.Steps)).Should(Equal("DAG"))
		after := map[string][]string{}
		for _, step := range owned.Spec.Workflow.Steps {
			after[step.Name] = step.DependsOn
		}
		Expect(after).Should(Equal(map[string][]string{
			"deploy-crate-v1-runtime":     nil,
			"deploy-crate-v1-definitions": {"deploy-crate-v1-runtime"},
			"deploy-crate-v2-runtime":     nil,
			"deploy-crate-v2-definitions": {"deploy-crate-v2-runtime"},
		}))
	})
})
