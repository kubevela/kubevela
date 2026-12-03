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
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
)

// The envtest API server authorizes with RBAC, so a SubjectAccessReview for a
// user with no bindings is denied.
var _ = Describe("An Application whose type is redirected, under definition RBAC", func() {
	ctx := context.Background()
	const (
		oldType = "ra-legacy-config"
		target  = "ra-config-next"
		denied  = `type "ra-legacy-config" is redirected to "ra-config-next", which user "ra-bob" cannot get`
	)
	var restore func()

	setGates := func(validate bool) {
		Expect(utilfeature.DefaultMutableFeatureGate.SetFromMap(map[string]bool{
			string(features.ValidateDefinitionPermissions): validate,
			string(features.AuthenticateApplication):       true,
		})).Should(Succeed())
	}

	BeforeEach(func() {
		validate := utilfeature.DefaultMutableFeatureGate.Enabled(features.ValidateDefinitionPermissions)
		authenticate := utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication)
		withUser := auth.AuthenticationWithUser
		auth.AuthenticationWithUser = true
		restore = func() {
			auth.AuthenticationWithUser = withUser
			Expect(utilfeature.DefaultMutableFeatureGate.SetFromMap(map[string]bool{
				string(features.ValidateDefinitionPermissions): validate,
				string(features.AuthenticateApplication):       authenticate,
			})).Should(Succeed())
		}
		setGates(true)

		def := cdConfigMapDefinition(target)
		labels, value, err := naming.ReplacesStamp([]string{oldType})
		Expect(err).ShouldNot(HaveOccurred())
		def.Labels, def.Annotations = labels, map[string]string{naming.AnnoReplacesKey: value}
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, def))).Should(Succeed())
	})

	AfterEach(func() { restore() })

	// reconcileAs reconciles an Application in its own namespace naming the
	// old type, recording username when it is not empty, and returns it as
	// it stands after the reconcile.
	reconcileAs := func(namespace, username string) *v1beta1.Application {
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).Should(Succeed())
		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: namespace}, Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "web", Type: oldType,
				Properties: &runtime.RawExtension{Raw: []byte(`{"value":"one"}`)}}}}}
		if username != "" {
			app.Annotations = map[string]string{oam.AnnotationApplicationUsername: username}
		}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)
		_, _ = testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		return app
	}

	parsed := func(app *v1beta1.Application) condition.Condition {
		return app.Status.GetCondition("Parsed")
	}

	It("refuses to render through a redirect the recorded user cannot get", func() {
		app := reconcileAs("ra-denied", "ra-bob")
		Expect(parsed(app).Status).Should(Equal(corev1.ConditionFalse))
		Expect(parsed(app).Message).Should(Equal(denied))
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRendering))
		Expect(app.Status.GetCondition(redirectedCondition).Message).Should(Equal(
			`component type "ra-legacy-config" is redirected to "ra-config-next" (not permitted)`))
	})

	It("renders through a redirect the recorded user can get", func() {
		role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "ra-get-config-next"}, Rules: []rbacv1.PolicyRule{{
			Verbs: []string{"get"}, APIGroups: []string{"core.oam.dev"}, Resources: []string{"componentdefinitions"}, ResourceNames: []string{target}}}}
		Expect(k8sClient.Create(ctx, role)).Should(Succeed())
		binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "ra-get-config-next"},
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
			Subjects: []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: "ra-carol"}}}
		Expect(k8sClient.Create(ctx, binding)).Should(Succeed())
		DeferCleanup(func() {
			Expect(k8sClient.Delete(ctx, binding)).Should(Succeed())
			Expect(k8sClient.Delete(ctx, role)).Should(Succeed())
		})

		app := reconcileAs("ra-allowed", "ra-carol")
		Expect(parsed(app).Status).Should(Equal(corev1.ConditionTrue))
		Expect(app.Status.GetCondition(redirectedCondition).Message).Should(Equal(
			`component type "ra-legacy-config" is redirected to "ra-config-next"`))
	})

	It("renders through a redirect with definition RBAC off", func() {
		setGates(false)
		app := reconcileAs("ra-gate-off", "ra-bob")
		Expect(parsed(app).Status).Should(Equal(corev1.ConditionTrue))
	})

	It("renders through a redirect when no user is recorded", func() {
		app := reconcileAs("ra-no-user", "")
		Expect(parsed(app).Status).Should(Equal(corev1.ConditionTrue))
	})
})
