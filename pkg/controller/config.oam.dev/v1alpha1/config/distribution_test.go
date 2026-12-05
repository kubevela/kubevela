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
	"encoding/json"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const distributedVersionsAnnotation = "config.oam.dev/distributed-versions"

// distributionOf is a distribution of cfgName as this CLI makes it, recording versions.
func distributionOf(cfgName string, versions map[string]string) *v1beta1.Application {
	spec, err := json.Marshal(map[string]interface{}{
		"configs": []map[string]string{{"name": cfgName, "namespace": "default"}},
		"targets": []map[string]string{{"clusterName": "local", "namespace": "target"}},
	})
	Expect(err).ShouldNot(HaveOccurred())
	annotations := map[string]string{
		apitypes.AnnotationConfigDistributionSpec: string(spec),
		oam.AnnotationPublishVersion:              "initial",
	}
	if versions != nil {
		raw, err := json.Marshal(versions)
		Expect(err).ShouldNot(HaveOccurred())
		annotations[distributedVersionsAnnotation] = string(raw)
	}
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{
			Name: "distribute-" + cfgName, Namespace: "default",
			Labels:      map[string]string{apitypes.LabelConfigCatalog: apitypes.CatalogConfigDistribution},
			Annotations: annotations,
		},
		Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{
			Name: "apply-once", Type: v1alpha1.ApplyOncePolicyType, Properties: rawExtension(map[string]bool{"enable": true}),
		}}, Components: []common.ApplicationComponent{{
			Name: "distribute-" + cfgName, Type: v1alpha1.RefObjectsComponentType,
			Properties: rawExtension(map[string]interface{}{"objects": []map[string]string{{"name": cfgName, "namespace": "default", "resource": "secret"}}}),
		}}},
	}
}

func availableConfig(ctx context.Context, name string) *configv1alpha1.Config {
	cfg := &configv1alpha1.Config{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       configv1alpha1.ConfigSpec{Properties: rawExtension(map[string]string{"password": "before"})},
	}
	Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
	eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(cfg), configv1alpha1.ConfigPhaseAvailable, cfg)
	return cfg
}

func publishVersionOf(ctx context.Context, app *v1beta1.Application) func() string {
	return func() string {
		got := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), got)).Should(Succeed())
		return got.Annotations[oam.AnnotationPublishVersion]
	}
}

func distributedVersionOf(ctx context.Context, app *v1beta1.Application, key string) func() string {
	return func() string {
		got := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), got)).Should(Succeed())
		versions := map[string]string{}
		_ = json.Unmarshal([]byte(got.Annotations[distributedVersionsAnnotation]), &versions)
		return versions[key]
	}
}

func secretVersionOf(ctx context.Context, name string) func() string {
	return func() string {
		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, secret)).Should(Succeed())
		return secret.ResourceVersion
	}
}

// recordedAfterTouch reconciles cfg without changing it, waits for app to record it, and
// returns app's publishVersion from then.
func recordedAfterTouch(ctx context.Context, cfg *configv1alpha1.Config, app *v1beta1.Application) string {
	patch := client.MergeFrom(cfg.DeepCopy())
	cfg.Labels = map[string]string{"touched": "true"}
	Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
	key := "default/" + cfg.Name
	Eventually(distributedVersionOf(ctx, app, key), 15*time.Second, 500*time.Millisecond).ShouldNot(BeEmpty())
	return publishVersionOf(ctx, app)()
}

var _ = Describe("Config distribution", func() {
	ctx := context.Background()

	It("publishes the distribution again when the Config's spec changes, and not on a reconcile that changes nothing", func() {
		cfg := availableConfig(ctx, "dist-edit")
		app := distributionOf(cfg.Name, map[string]string{"default/dist-edit": secretVersionOf(ctx, cfg.Name)()})
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		By("a metadata-only change reconciles the Config without publishing")
		patch := client.MergeFrom(cfg.DeepCopy())
		cfg.Labels = map[string]string{"touched": "true"}
		Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
		Consistently(publishVersionOf(ctx, app), 3*time.Second, 500*time.Millisecond).Should(Equal("initial"))

		By("a properties change publishes it again, recording the version of the Secret it wrote")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), cfg)).Should(Succeed())
		cfg.Spec.Properties = rawExtension(map[string]string{"password": "after"})
		Expect(k8sClient.Update(ctx, cfg)).Should(Succeed())
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal("initial"))
		Eventually(func() bool {
			return distributedVersionOf(ctx, app, "default/dist-edit")() == secretVersionOf(ctx, cfg.Name)()
		}, 15*time.Second, 500*time.Millisecond).Should(BeTrue())
	})

	It("publishes a distribution that has no record of the Config, then records it", func() {
		cfg := availableConfig(ctx, "dist-unrecorded")
		app := distributionOf(cfg.Name, nil)
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		patch := client.MergeFrom(cfg.DeepCopy())
		cfg.Labels = map[string]string{"touched": "true"}
		Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal("initial"))
		Eventually(distributedVersionOf(ctx, app, "default/dist-unrecorded"), 15*time.Second, 500*time.Millisecond).
			Should(Equal(secretVersionOf(ctx, cfg.Name)()))
	})

	It("publishes the distribution again when the Config's template changes what it renders", func() {
		ct := &configv1alpha1.ConfigTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "tmpl-dist", Namespace: "default"},
			Spec:       configv1alpha1.ConfigTemplateSpec{Template: testCUETemplate},
		}
		Expect(k8sClient.Create(ctx, ct)).Should(Succeed())
		Eventually(func() configv1alpha1.ConfigTemplatePhase {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ct), ct)).Should(Succeed())
			return ct.Status.Phase
		}, 15*time.Second, time.Second).Should(Equal(configv1alpha1.ConfigTemplatePhaseAvailable))
		cfg := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: "dist-tmpl", Namespace: "default"},
			Spec: configv1alpha1.ConfigSpec{
				TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: ct.Name, Namespace: "default"},
				Properties:  rawExtension(map[string]string{"username": "alice"}),
			},
		}
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(cfg), configv1alpha1.ConfigPhaseAvailable, cfg)
		app := distributionOf(cfg.Name, nil)
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		published := recordedAfterTouch(ctx, cfg, app)

		By("a template edit renders a different Secret for the same Config spec")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ct), ct)).Should(Succeed())
		ct.Spec.Template = strings.Replace(testCUETemplate, "username: parameter.username", "username: parameter.username\n\t\t\tregion: \"eu\"", 1)
		Expect(k8sClient.Update(ctx, ct)).Should(Succeed())
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal(published))
	})

	It("publishes the distribution again when the Config is deleted and created again", func() {
		cfg := availableConfig(ctx, "dist-recreate")
		app := distributionOf(cfg.Name, nil)
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		published := recordedAfterTouch(ctx, cfg, app)

		By("deleting the Config and its Secret, as garbage collection would, then creating it again")
		Expect(k8sClient.Delete(ctx, cfg)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: cfg.Name, Namespace: "default"}})).Should(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &configv1alpha1.Config{}))
		}, 15*time.Second, 500*time.Millisecond).Should(BeTrue())
		availableConfig(ctx, "dist-recreate")
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal(published))
	})

	It("leaves a distribution of another Config alone", func() {
		cfg := availableConfig(ctx, "dist-mine")
		other := distributionOf("dist-other", map[string]string{"default/dist-other": "1"})
		Expect(k8sClient.Create(ctx, other)).Should(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), cfg)).Should(Succeed())
		cfg.Spec.Properties = rawExtension(map[string]string{"password": "changed"})
		Expect(k8sClient.Update(ctx, cfg)).Should(Succeed())
		Consistently(publishVersionOf(ctx, other), 3*time.Second, 500*time.Millisecond).Should(Equal("initial"))
	})

	It("publishes the distribution again when the Secret a Config reads its properties from changes", func() {
		props := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "dist-from-props", Namespace: "default"},
			Data:       map[string][]byte{"properties": []byte(`{"password":"before"}`)},
		}
		Expect(k8sClient.Create(ctx, props)).Should(Succeed())
		cfg := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: "dist-from", Namespace: "default"},
			Spec: configv1alpha1.ConfigSpec{
				PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: props.Name}},
			},
		}
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(cfg), configv1alpha1.ConfigPhaseAvailable, cfg)
		app := distributionOf(cfg.Name, nil)
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		By("the first reconcile records the Config")
		patch := client.MergeFrom(cfg.DeepCopy())
		cfg.Labels = map[string]string{"touched": "true"}
		Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
		Eventually(distributedVersionOf(ctx, app, "default/dist-from"), 15*time.Second, 500*time.Millisecond).ShouldNot(BeEmpty())
		published := publishVersionOf(ctx, app)()
		recorded := distributedVersionOf(ctx, app, "default/dist-from")()

		By("an edit of the properties Secret publishes it again")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(props), props)).Should(Succeed())
		props.Data["properties"] = []byte(`{"password":"after"}`)
		Expect(k8sClient.Update(ctx, props)).Should(Succeed())
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal(published))
		Eventually(distributedVersionOf(ctx, app, "default/dist-from"), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal(recorded))
	})

	// A distribution made by an older CLI or VelaUX has no apply-once policy, so its trackers
	// would record the copies in full.
	It("adds apply-once to a distribution made without it, in the same publish", func() {
		cfg := availableConfig(ctx, "dist-old-shape")
		app := distributionOf(cfg.Name, nil)
		app.Spec.Policies = nil // as an older CLI or VelaUX made it
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		patch := client.MergeFrom(cfg.DeepCopy())
		cfg.Labels = map[string]string{"touched": "true"}
		Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal("initial"))

		got := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), got)).Should(Succeed())
		var applyOnce []v1beta1.AppPolicy
		for _, p := range got.Spec.Policies {
			if p.Type == v1alpha1.ApplyOncePolicyType {
				applyOnce = append(applyOnce, p)
			}
		}
		Expect(applyOnce).Should(HaveLen(1))
		spec := v1alpha1.ApplyOncePolicySpec{}
		Expect(json.Unmarshal(applyOnce[0].Properties.Raw, &spec)).Should(Succeed())
		Expect(spec.Enable).Should(BeTrue())
		Expect(spec.Rules).Should(BeEmpty(), "rules would record what they select in full")
	})

	It("leaves the policies of a distribution that already applies once", func() {
		cfg := availableConfig(ctx, "dist-new-shape")
		app := distributionOf(cfg.Name, nil)
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		patch := client.MergeFrom(cfg.DeepCopy())
		cfg.Labels = map[string]string{"touched": "true"}
		Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal("initial"))

		got := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), got)).Should(Succeed())
		Expect(got.Spec.Policies).Should(Equal(app.Spec.Policies))
	})

	// A distribution made before the upgrade can already record the Config's current version, so
	// no edit is coming to publish it.
	It("adds apply-once to a distribution at the Config's current version, and publishes it", func() {
		cfg := availableConfig(ctx, "dist-current-old-shape")
		app := distributionOf(cfg.Name, map[string]string{"default/" + cfg.Name: secretVersionOf(ctx, cfg.Name)()})
		app.Spec.Policies = nil // as an older CLI or VelaUX made it
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		patch := client.MergeFrom(cfg.DeepCopy())
		cfg.Labels = map[string]string{"touched": "true"}
		Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal("initial"))

		got := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), got)).Should(Succeed())
		Expect(legacyconfig.AppliesOnce(got)).Should(BeTrue())
	})

	It("writes nothing to a distribution at the Config's current version that already applies once", func() {
		cfg := availableConfig(ctx, "dist-current-new-shape")
		app := distributionOf(cfg.Name, map[string]string{"default/" + cfg.Name: secretVersionOf(ctx, cfg.Name)()})
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		written := app.ResourceVersion

		patch := client.MergeFrom(cfg.DeepCopy())
		cfg.Labels = map[string]string{"touched": "true"}
		Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
		Consistently(func() string {
			got := &v1beta1.Application{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), got)).Should(Succeed())
			return got.ResourceVersion
		}, 5*time.Second, 500*time.Millisecond).Should(Equal(written))
	})
})
