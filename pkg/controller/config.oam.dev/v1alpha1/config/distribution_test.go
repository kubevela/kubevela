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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const distributedVersionsAnnotation = "config.oam.dev/distributed-versions"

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
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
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

var _ = Describe("Config distribution", func() {
	ctx := context.Background()

	It("publishes the distribution again when the Config's spec changes, and not on a reconcile that changes nothing", func() {
		cfg := availableConfig(ctx, "dist-edit")
		app := distributionOf(cfg.Name, map[string]string{"default/dist-edit": fmt.Sprint(cfg.Generation)})
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		By("a metadata-only change reconciles the Config without publishing")
		patch := client.MergeFrom(cfg.DeepCopy())
		cfg.Labels = map[string]string{"touched": "true"}
		Expect(k8sClient.Patch(ctx, cfg, patch)).Should(Succeed())
		Consistently(publishVersionOf(ctx, app), 3*time.Second, 500*time.Millisecond).Should(Equal("initial"))

		By("a properties change publishes it again")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), cfg)).Should(Succeed())
		cfg.Spec.Properties = rawExtension(map[string]string{"password": "after"})
		Expect(k8sClient.Update(ctx, cfg)).Should(Succeed())
		Eventually(publishVersionOf(ctx, app), 15*time.Second, 500*time.Millisecond).ShouldNot(Equal("initial"))
		Eventually(distributedVersionOf(ctx, app, "default/dist-edit"), 15*time.Second, 500*time.Millisecond).
			Should(Equal(fmt.Sprint(cfg.Generation)))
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
			Should(Equal(fmt.Sprint(cfg.Generation)))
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
})
