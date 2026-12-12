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

package config

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
)

// outputsTemplate is a template whose Secret is plain and whose outputs are the given CUE.
func outputsTemplate(outputs string) string {
	return fmt.Sprintf(`
context: {
	name:      string
	namespace: string
}
template: {
	parameter: value: string
	output: {
		apiVersion: "v1"
		kind:       "Secret"
		stringData: value: parameter.value
	}
	outputs: {
%s
	}
}
`, outputs)
}

const (
	clusterRoleOutput = `
		"role": {
			apiVersion: "rbac.authorization.k8s.io/v1"
			kind:       "ClusterRole"
			metadata: name: "\(context.name)-role"
			rules: [{apiGroups: ["*"], resources: ["*"], verbs: ["*"]}]
		}`
	serviceAccountOutput = `
		"account": {
			apiVersion: "v1"
			kind:       "ServiceAccount"
			metadata: name: "\(context.name)-account"
		}`
	applicationOutput = `
		"app": {
			apiVersion: "core.oam.dev/v1beta1"
			kind:       "Application"
			metadata: name: "\(context.name)-app"
			spec: components: []
		}`
	configMapOutput = `
		"extra": {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: name: "\(context.name)-extra"
			data: value: parameter.value
		}`
	identityConfigMapOutput = `
		"extra": {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: {
				name: "\(context.name)-extra"
				annotations: "app.oam.dev/username": "system:admin"
			}
		}`
	movedConfigMapOutput = `
		"extra": {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: {
				name: "\(context.name)-extra"
				labels: "app.oam.dev/namespace": "kube-system"
			}
		}`
	serviceAccountIdentityConfigMapOutput = `
		"extra": {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: {
				name: "\(context.name)-extra"
				annotations: "app.oam.dev/service-account-name": "deployer"
			}
		}`
	templateConfigMapOutput = `
		"extra": {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: name: "config-template-\(context.name)"
			data: template: "metadata: name: \"minted\""
		}`
	tokenSecretOutput = `
		"token": {
			apiVersion: "v1"
			kind:       "Secret"
			type:       "kubernetes.io/service-account-token"
			metadata: {
				name: "\(context.name)-token"
				annotations: "kubernetes.io/service-account.name": "default"
			}
		}`
)

var _ = Describe("What a template's outputs may create", func() {
	ctx := context.Background()

	// createTemplate stores the template as a ConfigTemplate, or as the legacy ConfigMap.
	createTemplate := func(name, namespace string, scope configv1alpha1.ConfigTemplateScope, legacy bool, cueTemplate string) {
		GinkgoHelper()
		if legacy {
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: legacyconfig.TemplateConfigMapNamePrefix + name, Namespace: namespace},
				Data:       map[string]string{legacyconfig.SaveTemplateKey: cueTemplate},
			}
			Expect(k8sClient.Create(ctx, cm)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, cm) })
			return
		}
		ct := &configv1alpha1.ConfigTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec:       configv1alpha1.ConfigTemplateSpec{Scope: scope, Template: cueTemplate},
		}
		Expect(k8sClient.Create(ctx, ct)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, ct) })
		// a system template outside vela-system is reported as Error and still rendered from
		want := configv1alpha1.ConfigTemplatePhaseAvailable
		if legacyconfig.SystemScopeMisplaced(namespace, scope) {
			want = configv1alpha1.ConfigTemplatePhaseError
		}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ct), ct)).To(Succeed())
			g.Expect(ct.Status.Phase).To(Equal(want))
		}, 15*time.Second, time.Second).Should(Succeed())
	}

	createConfig := func(name, templateNamespace string) *configv1alpha1.Config {
		GinkgoHelper()
		cfg := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: configv1alpha1.ConfigSpec{
				TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: name, Namespace: templateNamespace},
				Properties:  rawExtension(map[string]string{"value": "hello"}),
			},
		}
		Expect(k8sClient.Create(ctx, cfg)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cfg) })
		return cfg
	}

	DescribeTable("refuses the render and creates nothing",
		func(name, templateNamespace string, scope configv1alpha1.ConfigTemplateScope, legacy bool, outputs, reason string, absent client.Object) {
			createTemplate(name, templateNamespace, scope, legacy, outputsTemplate(outputs))
			cfg := createConfig(name, templateNamespace)

			var got configv1alpha1.Config
			eventuallyConfigError(ctx, client.ObjectKeyFromObject(cfg), reason, &got)

			// refused before the Secret, so not even the Config's own Secret exists
			err := k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &corev1.Secret{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the Config's Secret")
			if absent != nil {
				err = k8sClient.Get(ctx, client.ObjectKeyFromObject(absent), absent)
				Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the refused output")
			}
		},
		Entry("a cluster-scoped object from a namespace-scoped template",
			"out-ns-clusterrole", "default", configv1alpha1.ConfigTemplateScopeNamespace, false,
			clusterRoleOutput, "may hold only ConfigMaps and Secrets",
			&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "out-ns-clusterrole-role"}}),
		Entry("an Application from a namespace-scoped template",
			"out-ns-application", "default", configv1alpha1.ConfigTemplateScopeNamespace, false,
			applicationOutput, "may hold only ConfigMaps and Secrets", nil),
		Entry("a ServiceAccount from a legacy ConfigMap template outside vela-system",
			"out-legacy-account", "default", configv1alpha1.ConfigTemplateScopeNamespace, true,
			serviceAccountOutput, "may hold only ConfigMaps and Secrets",
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "out-legacy-account-account", Namespace: "default"}}),
		Entry("a ServiceAccount from a template that only declares itself system",
			"out-misplaced-account", "default", configv1alpha1.ConfigTemplateScopeSystem, false,
			serviceAccountOutput, "may hold only ConfigMaps and Secrets",
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "out-misplaced-account-account", Namespace: "default"}}),
		Entry("a service account token from a namespace-scoped template",
			"out-ns-token", "default", configv1alpha1.ConfigTemplateScopeNamespace, false,
			tokenSecretOutput, "must not be of type kubernetes.io/service-account-token",
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "out-ns-token-token", Namespace: "default"}}),
		Entry("an object naming the identity an Application runs as",
			"out-ns-identity", "default", configv1alpha1.ConfigTemplateScopeNamespace, false,
			identityConfigMapOutput, "must not set the annotation app.oam.dev/username",
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "out-ns-identity-extra", Namespace: "default"}}),
		Entry("an object naming the namespace a Config is used from, even from a system template",
			"out-sys-moved", apitypes.DefaultKubeVelaNS, configv1alpha1.ConfigTemplateScopeSystem, false,
			movedConfigMapOutput, "must not set the label app.oam.dev/namespace",
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "out-sys-moved-extra", Namespace: "default"}}),
		Entry("an object naming the service account an Application runs as, even from a system template",
			"out-sys-sa-identity", apitypes.DefaultKubeVelaNS, configv1alpha1.ConfigTemplateScopeSystem, false,
			serviceAccountIdentityConfigMapOutput, "must not set the annotation app.oam.dev/service-account-name",
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "out-sys-sa-identity-extra", Namespace: "default"}}),
		Entry("a legacy config template ConfigMap from a namespace-scoped template",
			"out-ns-minted", "default", configv1alpha1.ConfigTemplateScopeNamespace, false,
			templateConfigMapOutput, "must not be named config-template-",
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "config-template-out-ns-minted", Namespace: "default"}}),
		Entry("a legacy config template ConfigMap, even from a system template",
			"out-sys-minted", apitypes.DefaultKubeVelaNS, configv1alpha1.ConfigTemplateScopeSystem, false,
			templateConfigMapOutput, "must not be named config-template-",
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "config-template-out-sys-minted", Namespace: "default"}}),
	)

	DescribeTable("applies the render",
		func(name, templateNamespace string, scope configv1alpha1.ConfigTemplateScope, legacy bool, outputs string, created client.Object) {
			createTemplate(name, templateNamespace, scope, legacy, outputsTemplate(outputs))
			cfg := createConfig(name, templateNamespace)

			var got configv1alpha1.Config
			eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(cfg), configv1alpha1.ConfigPhaseAvailable, &got)
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(created), created)).To(Succeed())
			Expect(metav1.IsControlledBy(created, &got)).To(BeTrue())
			// a cluster-scoped output outlives its Config, so the spec removes it
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, created) })
		},
		Entry("a ConfigMap from a namespace-scoped template",
			"out-ns-configmap", "default", configv1alpha1.ConfigTemplateScopeNamespace, false, configMapOutput,
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "out-ns-configmap-extra", Namespace: "default"}}),
		Entry("a ConfigMap from a legacy ConfigMap template outside vela-system",
			"out-legacy-configmap", "default", configv1alpha1.ConfigTemplateScopeNamespace, true, configMapOutput,
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "out-legacy-configmap-extra", Namespace: "default"}}),
		Entry("another namespaced kind from a system template",
			"out-sys-account", apitypes.DefaultKubeVelaNS, configv1alpha1.ConfigTemplateScopeSystem, false, serviceAccountOutput,
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "out-sys-account-account", Namespace: "default"}}),
		Entry("a cluster-scoped object from a system template",
			"out-sys-clusterrole", apitypes.DefaultKubeVelaNS, configv1alpha1.ConfigTemplateScopeSystem, false, clusterRoleOutput,
			&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "out-sys-clusterrole-role"}}),
		Entry("another namespaced kind from a legacy ConfigMap template in vela-system",
			"out-sys-legacy-account", apitypes.DefaultKubeVelaNS, configv1alpha1.ConfigTemplateScopeNamespace, true, serviceAccountOutput,
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "out-sys-legacy-account-account", Namespace: "default"}}),
	)

	It("refuses a service account token as a namespace-scoped template's own Secret", func() {
		tmpl := &legacyconfig.ResolvedTemplate{Name: "t", Namespace: "default"}
		token := &corev1.Secret{Type: corev1.SecretTypeServiceAccountToken}
		Expect(checkOutputs(tmpl, token, nil)).
			To(MatchError(ContainSubstring("template.output must not be a Secret of type kubernetes.io/service-account-token")))

		system := &legacyconfig.ResolvedTemplate{Name: "t", Namespace: apitypes.DefaultKubeVelaNS, Scope: string(configv1alpha1.ConfigTemplateScopeSystem)}
		Expect(checkOutputs(system, token, nil)).To(Succeed())
	})

	It("checks nothing for a Config with no template", func() {
		Expect(checkOutputs(nil, &corev1.Secret{}, nil)).To(Succeed())
	})
})
