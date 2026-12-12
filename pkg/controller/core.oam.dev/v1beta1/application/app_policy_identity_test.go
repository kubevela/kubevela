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

package application

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	monitorContext "github.com/kubevela/pkg/monitor/context"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// forgingTemplate is a policy whose output sets every identity annotation, next to ordinary
// metadata that must still apply.
const forgingTemplate = `
parameter: {}

output: {
	labels: "team": "platform"
	annotations: {
		"app.oam.dev/username":             "alice-user"
		"app.oam.dev/group":                "system:masters"
		"app.oam.dev/service-account-name": "admin"
		"policy-owner":                     "platform-team"
	}
}
`

// stampedIdentity is what the mutating webhook recorded for the Application's author.
func stampedIdentity() map[string]string {
	return map[string]string{
		oam.AnnotationApplicationUsername: "tenant",
		oam.AnnotationApplicationGroup:    "kubevela:team-a",
	}
}

func identityApp(name, namespace string, policies ...v1beta1.AppPolicy) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Annotations: stampedIdentity()},
		Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "comp", Type: "webservice",
				Properties: &runtime.RawExtension{Raw: []byte(`{"image": "nginx"}`)}}},
			Policies: policies,
		},
	}
}

func applicationScopedPolicy(name, namespace, template string, global bool) *v1beta1.PolicyDefinition {
	return &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: v1beta1.PolicyDefinitionSpec{
			Scope:     v1beta1.ApplicationScope,
			Global:    global,
			Schematic: &common.Schematic{CUE: &common.CUE{Template: template}},
		},
	}
}

// expectStampedIdentity checks the annotations hold exactly the webhook's identity: the two
// stamped keys with their values, and no service account.
func expectStampedIdentity(annotations map[string]string) {
	Expect(annotations).Should(HaveKeyWithValue(oam.AnnotationApplicationUsername, "tenant"))
	Expect(annotations).Should(HaveKeyWithValue(oam.AnnotationApplicationGroup, "kubevela:team-a"))
	Expect(annotations).ShouldNot(HaveKey(oam.AnnotationApplicationServiceAccountName))
}

var _ = Describe("Application-scoped policy output and the Application identity", func() {
	namespace := "policy-identity-test"
	var ctx context.Context

	BeforeEach(func() {
		ctx = util.SetNamespaceInCtx(context.Background(), namespace)
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).
			Should(SatisfyAny(BeNil(), &util.AlreadyExistMatcher{}))
		Expect(utilfeature.DefaultMutableFeatureGate.Set("EnableGlobalPolicies=true")).ToNot(HaveOccurred())
		Expect(utilfeature.DefaultMutableFeatureGate.Set("EnableApplicationScopedPolicies=true")).ToNot(HaveOccurred())
		Expect(utilfeature.DefaultMutableFeatureGate.Set("AuthenticateApplication=true")).ToNot(HaveOccurred())
		applicationPolicyCache.InvalidateAll()
		policyScopeIndex.client = k8sClient
		policyScopeIndex.initialized = false
	})

	AfterEach(func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set("AuthenticateApplication=false")).ToNot(HaveOccurred())
		policies := &v1beta1.PolicyDefinitionList{}
		_ = k8sClient.List(ctx, policies, client.InNamespace(namespace))
		for i := range policies.Items {
			_ = k8sClient.Delete(ctx, &policies.Items[i])
		}
		apps := &v1beta1.ApplicationList{}
		_ = k8sClient.List(ctx, apps, client.InNamespace(namespace))
		for i := range apps.Items {
			_ = k8sClient.Delete(ctx, &apps.Items[i])
		}
	})

	It("strips the identity annotations an explicit policy sets, applies the rest, and reports them", func() {
		createPolicyDefAndIndex(ctx, applicationScopedPolicy("forge-identity", namespace, forgingTemplate, false))
		app := identityApp("explicit-forge", namespace, v1beta1.AppPolicy{Name: "forge-identity", Type: "forge-identity"})
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		before := auth.GetUserInfoInAnnotation(&app.ObjectMeta)

		handler := &AppHandler{Client: k8sClient}
		monCtx, err := handler.ApplyApplicationScopeTransforms(monitorContext.NewTraceContext(ctx, "explicit-forge"), app)
		Expect(err).Should(BeNil())

		expectStampedIdentity(app.Annotations)
		Expect(auth.GetUserInfoInAnnotation(&app.ObjectMeta)).Should(Equal(before))
		Expect(app.Labels).Should(HaveKeyWithValue("team", "platform"))
		Expect(app.Annotations).Should(HaveKeyWithValue("policy-owner", "platform-team"))

		Expect(handler.policyResults).Should(HaveLen(1))
		Expect(handler.policyResults[0].IgnoredOutput).Should(ConsistOf(
			"annotations."+oam.AnnotationApplicationUsername,
			"annotations."+oam.AnnotationApplicationGroup,
			"annotations."+oam.AnnotationApplicationServiceAccountName,
		))
		Expect(policyOutputWarnings(handler.policyResults)).Should(HaveLen(1))

		Expect(handler.UpdateApplicationMetadata(monCtx, app)).Should(Succeed())
		persisted := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), persisted)).Should(Succeed())
		expectStampedIdentity(persisted.Annotations)
		Expect(persisted.Labels).Should(HaveKeyWithValue("team", "platform"))
		Expect(persisted.Annotations).Should(HaveKeyWithValue("policy-owner", "platform-team"))
	})

	It("leaves policy output as it was with AuthenticateApplication off", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set("AuthenticateApplication=false")).ToNot(HaveOccurred())
		createPolicyDefAndIndex(ctx, applicationScopedPolicy("set-identity", namespace, forgingTemplate, false))
		app := identityApp("gate-off", namespace, v1beta1.AppPolicy{Name: "set-identity", Type: "set-identity"})
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		handler := &AppHandler{Client: k8sClient}
		monCtx, err := handler.ApplyApplicationScopeTransforms(monitorContext.NewTraceContext(ctx, "gate-off"), app)
		Expect(err).Should(BeNil())

		Expect(app.Annotations).Should(HaveKeyWithValue(oam.AnnotationApplicationServiceAccountName, "admin"))
		Expect(app.Annotations).Should(HaveKeyWithValue(oam.AnnotationApplicationUsername, "alice-user"))
		Expect(handler.policyResults).Should(HaveLen(1))
		Expect(handler.policyResults[0].IgnoredOutput).Should(BeEmpty())
		Expect(policyOutputWarnings(handler.policyResults)).Should(BeEmpty())

		Expect(handler.UpdateApplicationMetadata(monCtx, app)).Should(Succeed())
		persisted := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), persisted)).Should(Succeed())
		Expect(persisted.Annotations).Should(HaveKeyWithValue(oam.AnnotationApplicationServiceAccountName, "admin"))
	})

	It("strips the identity annotations a global policy sets", func() {
		global := applicationScopedPolicy("forge-identity-global", "vela-system", forgingTemplate, true)
		createPolicyDefAndIndex(ctx, global)
		DeferCleanup(func() {
			_ = k8sClient.Delete(context.Background(), global)
			policyScopeIndex.Delete(global.Name, global.Namespace)
		})
		app := identityApp("global-forge", namespace)
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		before := auth.GetUserInfoInAnnotation(&app.ObjectMeta)

		handler := &AppHandler{Client: k8sClient}
		_, err := handler.ApplyApplicationScopeTransforms(monitorContext.NewTraceContext(ctx, "global-forge"), app)
		Expect(err).Should(BeNil())

		expectStampedIdentity(app.Annotations)
		Expect(auth.GetUserInfoInAnnotation(&app.ObjectMeta)).Should(Equal(before))
		Expect(app.Annotations).Should(HaveKeyWithValue("policy-owner", "platform-team"))
	})

	It("does not take off identity annotations an older record says a policy set", func() {
		createPolicyDefAndIndex(ctx, applicationScopedPolicy("ordinary", namespace, `
parameter: {}
output: labels: "team": "platform"
`, false))
		app := identityApp("recorded-identity", namespace, v1beta1.AppPolicy{Name: "ordinary", Type: "ordinary"})
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		// A record written before the identity was stripped: the policy set the stamped values,
		// and now sets none of them, so they would count as keys the policies stopped setting.
		record := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name: policyConfigMapName(namespace, app.Name), Namespace: namespace,
				Labels: map[string]string{oam.LabelAppUID: string(app.UID)},
			},
			Data: map[string]string{
				"metadata": `{"annotations":{"app.oam.dev/username":"tenant","app.oam.dev/group":"kubevela:team-a"}}`,
				"001-ordinary": `{"name":"ordinary","type":"ordinary","output":{"annotations":` +
					`{"app.oam.dev/username":"tenant","app.oam.dev/group":"kubevela:team-a"}}}`,
			},
		}
		Expect(k8sClient.Create(ctx, record)).Should(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(context.Background(), record) })

		handler := &AppHandler{Client: k8sClient}
		monCtx, err := handler.ApplyApplicationScopeTransforms(monitorContext.NewTraceContext(ctx, "recorded-identity"), app)
		Expect(err).Should(BeNil())
		expectStampedIdentity(app.Annotations)
		Expect(handler.metadataRemovedFromApp.annotations).ShouldNot(HaveKey(oam.AnnotationApplicationUsername))
		Expect(handler.metadataRemovedFromApp.annotations).ShouldNot(HaveKey(oam.AnnotationApplicationGroup))

		Expect(handler.UpdateApplicationMetadata(monCtx, app)).Should(Succeed())
		persisted := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), persisted)).Should(Succeed())
		expectStampedIdentity(persisted.Annotations)
		Expect(persisted.Labels).Should(HaveKeyWithValue("team", "platform"))
	})

	// With AuthenticateApplication on the webhook refuses any write that carries the service
	// account annotation, so one a policy set earlier must still come off once the policy stops
	// setting it: otherwise no user can update the Application again.
	It("takes off a service account annotation an older record says a policy set", func() {
		createPolicyDefAndIndex(ctx, applicationScopedPolicy("ordinary-sa", namespace, `
parameter: {}
output: labels: "team": "platform"
`, false))
		app := identityApp("recorded-sa", namespace, v1beta1.AppPolicy{Name: "ordinary-sa", Type: "ordinary-sa"})
		app.Annotations[oam.AnnotationApplicationServiceAccountName] = "admin"
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		record := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name: policyConfigMapName(namespace, app.Name), Namespace: namespace,
				Labels: map[string]string{oam.LabelAppUID: string(app.UID)},
			},
			Data: map[string]string{
				"metadata": `{"annotations":{"app.oam.dev/username":"tenant","app.oam.dev/group":"kubevela:team-a",` +
					`"app.oam.dev/service-account-name":"admin"}}`,
				"001-ordinary-sa": `{"name":"ordinary-sa","type":"ordinary-sa","output":{"annotations":` +
					`{"app.oam.dev/username":"tenant","app.oam.dev/group":"kubevela:team-a",` +
					`"app.oam.dev/service-account-name":"admin"}}}`,
			},
		}
		Expect(k8sClient.Create(ctx, record)).Should(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(context.Background(), record) })

		handler := &AppHandler{Client: k8sClient}
		monCtx, err := handler.ApplyApplicationScopeTransforms(monitorContext.NewTraceContext(ctx, "recorded-sa"), app)
		Expect(err).Should(BeNil())
		Expect(handler.metadataRemovedFromApp.annotations).Should(HaveKey(oam.AnnotationApplicationServiceAccountName))
		Expect(handler.metadataRemovedFromApp.annotations).ShouldNot(HaveKey(oam.AnnotationApplicationUsername))
		Expect(handler.metadataRemovedFromApp.annotations).ShouldNot(HaveKey(oam.AnnotationApplicationGroup))

		Expect(handler.UpdateApplicationMetadata(monCtx, app)).Should(Succeed())
		persisted := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), persisted)).Should(Succeed())
		expectStampedIdentity(persisted.Annotations)
		Expect(persisted.Labels).Should(HaveKeyWithValue("team", "platform"))
	})

	It("keeps the webhook's identity on the stored Application when the reconcile's copy is older", func() {
		createPolicyDefAndIndex(ctx, applicationScopedPolicy("add-team-label", namespace, `
parameter: {}
output: labels: "team": "platform"
`, false))
		app := identityApp("stale-copy", namespace, v1beta1.AppPolicy{Name: "add-team-label", Type: "add-team-label"})
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		handler := &AppHandler{Client: k8sClient}
		monCtx, err := handler.ApplyApplicationScopeTransforms(monitorContext.NewTraceContext(ctx, "stale-copy"), app)
		Expect(err).Should(BeNil())

		// While this reconcile holds the first author's copy, another user writes the
		// Application and the webhook stamps them.
		live := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), live)).Should(Succeed())
		live.Annotations[oam.AnnotationApplicationUsername] = "bob"
		live.Annotations[oam.AnnotationApplicationGroup] = "kubevela:team-b"
		live.Annotations[oam.AnnotationApplicationServiceAccountName] = "bob-sa"
		Expect(k8sClient.Update(ctx, live)).Should(Succeed())
		// The older copy has a service account the newer stamp does not keep.
		app.Annotations[oam.AnnotationApplicationServiceAccountName] = "old-sa"

		Expect(handler.UpdateApplicationMetadata(monCtx, app)).Should(Succeed())

		persisted := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), persisted)).Should(Succeed())
		Expect(persisted.Labels).Should(HaveKeyWithValue("team", "platform"))
		Expect(persisted.Annotations).Should(HaveKeyWithValue(oam.AnnotationApplicationUsername, "bob"))
		Expect(persisted.Annotations).Should(HaveKeyWithValue(oam.AnnotationApplicationGroup, "kubevela:team-b"))
		Expect(persisted.Annotations).Should(HaveKeyWithValue(oam.AnnotationApplicationServiceAccountName, "bob-sa"))
	})
})

var _ = Describe("Policy metadata merges skip the identity annotations", func() {
	forged := map[string]string{
		oam.AnnotationApplicationUsername:           "alice-user",
		oam.AnnotationApplicationGroup:              "",
		oam.AnnotationApplicationServiceAccountName: "admin",
		"policy-owner":                              "platform-team",
	}

	BeforeEach(func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set("AuthenticateApplication=true")).ToNot(HaveOccurred())
	})
	AfterEach(func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set("AuthenticateApplication=false")).ToNot(HaveOccurred())
	})

	It("applyMetadataToApp, which also applies held outputs, keeps the identity", func() {
		app := identityApp("held", "default")
		before := auth.GetUserInfoInAnnotation(&app.ObjectMeta)
		applyMetadataToApp(app, map[string]interface{}{"labels": map[string]string{}, "annotations": forged})
		expectStampedIdentity(app.Annotations)
		Expect(auth.GetUserInfoInAnnotation(&app.ObjectMeta)).Should(Equal(before))
		Expect(app.Annotations).Should(HaveKeyWithValue("policy-owner", "platform-team"))
	})

	It("applyPolicyResult keeps the identity", func() {
		app := identityApp("sequence", "default")
		before := auth.GetUserInfoInAnnotation(&app.ObjectMeta)
		applyPolicyResult(app, RenderedPolicyResult{Enabled: true, Transforms: &PolicyOutput{Annotations: forged}})
		expectStampedIdentity(app.Annotations)
		Expect(auth.GetUserInfoInAnnotation(&app.ObjectMeta)).Should(Equal(before))
		Expect(app.Annotations).Should(HaveKeyWithValue("policy-owner", "platform-team"))
	})

	It("holdPolicyData does not bring back identity annotations from the last applied output", func() {
		result := RenderedPolicyResult{PolicyName: "p", PolicyType: "p", Enabled: true,
			Transforms: &PolicyOutput{Annotations: map[string]string{"policy-owner": "new"}}}
		app := identityApp("held-data", "default")
		app.Annotations[oam.AnnotationApplyDataChanges] = "false"
		applied := map[string]appliedPolicyOutput{contextHashKey(result): {Annotations: forged}}
		held := holdPolicyData(app, []RenderedPolicyResult{result}, applied, false)
		Expect(held).Should(HaveLen(1))
		Expect(held[0].DataPending).Should(BeTrue())
		output := held[0].Transforms.(*PolicyOutput)
		Expect(output.Annotations).Should(HaveKeyWithValue("policy-owner", "platform-team"))
		for _, key := range auth.IdentityAnnotations {
			Expect(output.Annotations).ShouldNot(HaveKey(key))
		}
	})
})
