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

package addoncratetest

import (
	"context"
	"regexp"
	"strings"

	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// sourceCacheKeyPattern finds the key a stamped source template's $internal block declares.
var sourceCacheKeyPattern = regexp.MustCompile(`(?m)^\s*key:\s*"([^"]*)"`)

// sourceCacheKey is the cache key a stamped source template declares, "" without one.
func sourceCacheKey(template string) string {
	if m := sourceCacheKeyPattern.FindStringSubmatch(template); m != nil {
		return m[1]
	}
	return ""
}

// requireControllerGates fails unless the controller runs with every gate on.
func requireControllerGates(ctx context.Context, gates ...string) {
	args := getVelaCore(ctx).Spec.Template.Spec.Containers[0].Args
	for _, gate := range gates {
		Expect(args).Should(ContainElement("--feature-gates="+gate+"=true"),
			"this scenario needs vela-core with %s on (makefiles/e2e.mk e2e-setup-core-wo-auth sets it)", gate)
	}
}

// expectRefused creates app and expects it refused with fragment, at admission
// or, when admitted, in its status.
func expectRefused(ctx context.Context, app *v1beta1.Application, fragment string) {
	if err := k8sClient.Create(ctx, app); err != nil {
		Expect(err.Error()).Should(ContainSubstring(fragment), app.Name)
		return
	}
	waitAppStatusContains(ctx, app.Namespace, app.Name, fragment, shortWait)
	Expect(mustGetApp(ctx, app.Namespace, app.Name).Status.Phase).ShouldNot(Equal(common.ApplicationRunning), app.Name)
}

// flowApplication binds the source as cfg, echoes its tier into a ConfigMap,
// applies the policy, and runs the step once and once more as a sub-step.
func flowApplication(ns, name, sourceType, policyType, stepType string) *v1beta1.Application {
	noteStep := func(stepName, ran string) workflowv1alpha1.WorkflowStepBase {
		return workflowv1alpha1.WorkflowStepBase{Name: stepName, Type: stepType, Properties: rawExtension(map[string]interface{}{
			"name": name + "-" + stepName, "data": map[string]interface{}{"ran": ran},
		})}
	}
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: map[string]string{oam.AnnotationCelExpressions: "true"}},
		Spec: v1beta1.ApplicationSpec{
			Sources: []v1beta1.ApplicationSource{{
				Name: "cfg", Type: sourceType, Properties: rawExtension(map[string]interface{}{"name": "flow-input"}),
			}},
			Components: []common.ApplicationComponent{{
				Name: "echo", Type: "k8s-objects", Properties: rawExtension(map[string]interface{}{"objects": []interface{}{map[string]interface{}{
					"apiVersion": "v1", "kind": "ConfigMap",
					"metadata": map[string]interface{}{"name": name + "-echo"},
					"data":     map[string]interface{}{"tier": "$(source.cfg.data.tier)"},
				}}}),
			}},
			Policies: []v1beta1.AppPolicy{{
				Name: "tag", Type: policyType, Properties: rawExtension(map[string]interface{}{"by": "scenario-24"}),
			}},
			Workflow: &v1beta1.Workflow{Steps: []workflowv1alpha1.WorkflowStep{
				{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "deploy", Type: "deploy",
					Properties: rawExtension(map[string]interface{}{"policies": []interface{}{}})}},
				{WorkflowStepBase: noteStep("note", "step")},
				{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "group", Type: "step-group"},
					SubSteps: []workflowv1alpha1.WorkflowStepBase{noteStep("sub-note", "sub-step")}},
			}},
		},
	}
}

var _ = Describe("Crates shipping sources, policies and workflow steps", func() {
	ctx := context.Background()

	// --- Scenario 24 ---
	// flow-suite bundles flow-kit inline. Its v1 line ships a source, an
	// Application-scoped policy and a workflow step, which an Application in
	// the scenario namespace names in Form 3.
	Context("a crate's source, policy and workflow step, each named in Form 3 (scenario 24)", Ordered, Label("addon-crate-scenario-24"), func() {
		scope := scenarioScopes["24"]
		consumers := []string{"flow-app", "bare-source", "bare-policy", "bare-step", "missing-line"}
		var appName, addonApp, crateApp, testNS string
		var sourceName, policyName, stepName string
		var sourceRef, policyRef, stepRef string
		BeforeAll(func() {
			requireControllerGates(ctx, "EnableCelExpressions", "EnableApplicationScopedPolicies")
			appName = scope.Text("flow-suite")
			addonApp = scope.Text("addon-flow-suite")
			crateApp = scope.Text("crate-flow-kit")
			testNS = scope.Namespace
			sourceName, policyName, stepName = scope.Text("flow-kit-v1-flow-config"), scope.Text("flow-kit-v1-flow-tag"), scope.Text("flow-kit-v1-flow-note")
			sourceRef, policyRef, stepRef = scope.Text("flow-kit/v1/flow-config"), scope.Text("flow-kit/v1/flow-tag"), scope.Text("flow-kit/v1/flow-note")
			scope.prepare(ctx)
			DeferCleanup(func() {
				// Source cache entries live in vela-system, outside the scenario
				// namespace, so they go once nothing that binds the source can rewrite them.
				for _, name := range consumers {
					deleteApp(ctx, testNS, name)
				}
				for _, name := range consumers {
					waitAppGone(ctx, testNS, name, reconcileWait)
				}
				byName := client.MatchingLabels{veltypes.LabelSourceDefinitionName: sourceName}
				entry := &unstructured.Unstructured{}
				entry.SetGroupVersionKind(configv1alpha1.ConfigGroupVersionKind)
				Expect(client.IgnoreNotFound(k8sClient.DeleteAllOf(ctx, entry, client.InNamespace(systemNS), byName))).Should(Succeed())
				Expect(client.IgnoreNotFound(k8sClient.DeleteAllOf(ctx, &corev1.Secret{}, client.InNamespace(systemNS), byName))).Should(Succeed())
			})
		})

		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, scope.Text("flow-suite"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, appName, installWait)
			waitAppRunning(ctx, systemNS, addonApp, shortWait)
			waitAppRunning(ctx, systemNS, crateApp, shortWait)
			Expect(k8sClient.Create(ctx, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "flow-input", Namespace: testNS},
				Data:       map[string]string{"tier": "gold"},
			})).Should(Succeed())
		})

		It("installs each kind under its crate identity", func() {
			source := &v1beta1.SourceDefinition{}
			policy := &v1beta1.PolicyDefinition{}
			step := &v1beta1.WorkflowStepDefinition{}
			for _, def := range []struct {
				obj         client.Object
				name, short string
				crate, line func() string
			}{
				{source, sourceName, "flow-config", func() string { return source.Spec.Crate }, func() string { return source.Spec.APIVersion }},
				{policy, policyName, "flow-tag", func() string { return policy.Spec.Crate }, func() string { return policy.Spec.APIVersion }},
				{step, stepName, "flow-note", func() string { return step.Spec.Crate }, func() string { return step.Spec.APIVersion }},
			} {
				Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Namespace: testNS, Name: def.name}, def.obj)).Should(Succeed(), def.name)
				Expect(def.crate()).Should(Equal(scope.Text("flow-kit")), def.name)
				Expect(def.line()).Should(Equal("v1"), def.name)
				Expect(def.obj.GetLabels()).Should(SatisfyAll(
					HaveKeyWithValue(veltypes.LabelDefinitionCrate, scope.Text("flow-kit")),
					HaveKeyWithValue(veltypes.LabelDefinitionCrateAPIVersion, "v1"),
					HaveKeyWithValue(veltypes.LabelDefinitionName, scope.Text(def.short)),
				), def.name)
				Expect(def.obj.GetAnnotations()).Should(HaveKeyWithValue(veltypes.AnnoDefinitionCrateFullName, def.name))
			}
			Expect(policy.Spec.Scope).Should(Equal(v1beta1.ApplicationScope))
		})

		It("keys the source's cache by its installed name", func() {
			source := &v1beta1.SourceDefinition{}
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Namespace: testNS, Name: sourceName}, source)).Should(Succeed())
			template := source.Spec.Schematic.CUE.Template
			Expect(sourceCacheKey(template)).Should(HavePrefix(sourceName+"-"), template)
		})

		It("runs an Application naming each kind in Form 3, and each takes effect", func() {
			app := flowApplication(testNS, "flow-app", sourceRef, policyRef, stepRef)
			// The webhook reads definitions from a cache that can lag the crate install.
			Eventually(func() error { return k8sClient.Create(ctx, app.DeepCopy()) }, shortWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, testNS, "flow-app", reconcileWait)

			By("the source's value in the component's output")
			echo, err := getConfigMap(ctx, testNS, "flow-app-echo")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(echo.Data).Should(HaveKeyWithValue("tier", "gold"))

			By("the policy's label on the Application")
			Eventually(func(g Gomega) {
				g.Expect(getAppG(g, ctx, testNS, "flow-app").Labels).Should(HaveKeyWithValue("flow.example.com/tagged-by", "scenario-24"))
			}, shortWait, pollInterval).Should(Succeed())

			By("the ConfigMaps the step and the sub-step applied")
			for name, ran := range map[string]string{"flow-app-note": "step", "flow-app-sub-note": "sub-step"} {
				cm, err := getConfigMap(ctx, testNS, name)
				Expect(err).ShouldNot(HaveOccurred(), name)
				Expect(cm.Data).Should(HaveKeyWithValue("ran", ran), name)
			}
		})

		It("labels the source's cache entry with the installed name", func() {
			Eventually(func(g Gomega) {
				entries := &unstructured.UnstructuredList{}
				entries.SetGroupVersionKind(configv1alpha1.SchemeGroupVersion.WithKind("ConfigList"))
				g.Expect(k8sClient.List(ctx, entries, client.InNamespace(systemNS),
					client.MatchingLabels{veltypes.LabelSourceDefinitionName: sourceName})).Should(Succeed())
				g.Expect(entries.Items).ShouldNot(BeEmpty())
				for _, entry := range entries.Items {
					g.Expect(entry.GetLabels()).Should(HaveKeyWithValue(veltypes.LabelSourceDefinitionNamespace, testNS), entry.GetName())
				}
			}, shortWait, pollInterval).Should(Succeed())
		})

		It("refuses a bare name for each kind, naming its Form 3 reference", func() {
			hint := func(ref string) string {
				return "crate-backed definitions of that name: " + ref + "; use {crate}/{apiVersion}/{name} (Form 3)"
			}
			expectRefused(ctx, flowApplication(testNS, "bare-source", scope.Text("flow-config"), policyRef, stepRef), hint(sourceRef))
			expectRefused(ctx, flowApplication(testNS, "bare-policy", sourceRef, scope.Text("flow-tag"), stepRef), hint(policyRef))
			expectRefused(ctx, flowApplication(testNS, "bare-step", sourceRef, policyRef, scope.Text("flow-note")), hint(stepRef))
		})

		It("refuses a line the crate has not installed, in crate terms", func() {
			missing := strings.Replace(stepRef, "/v1/", "/v2/", 1)
			expectRefused(ctx, flowApplication(testNS, "missing-line", sourceRef, policyRef, missing),
				"crate "+scope.Text("flow-kit")+" has no line v2 installed")
		})
	})
})
