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
	"errors"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
)

// cdFaultyClient fails a Get of a TraitDefinition named failGet, and a List
// selecting on failListLabel; everything else reaches the API server.
type cdFaultyClient struct {
	client.Client
	failGet       string
	failListLabel string
}

var errCDAPIServer = errors.New("apiserver unavailable")

func (c *cdFaultyClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*v1beta1.TraitDefinition); ok && c.failGet != "" && key.Name == c.failGet {
		return errCDAPIServer
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *cdFaultyClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	lo := &client.ListOptions{}
	lo.ApplyOptions(opts)
	if c.failListLabel != "" && lo.LabelSelector != nil && strings.Contains(lo.LabelSelector.String(), c.failListLabel) {
		return errCDAPIServer
	}
	return c.Client.List(ctx, list, opts...)
}

func cdReconcilerWith(cli client.Client) *Reconciler {
	return &Reconciler{Client: cli, Scheme: testScheme, Recorder: reconciler.Recorder, options: reconciler.options}
}

func cdConfigMapDefinition(name string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload: common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "v1", Kind: "ConfigMap"}},
			Schematic: &common.Schematic{CUE: &common.CUE{Template: `output: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name
	data: value: parameter.value
}
parameter: value: string`}}}}
}

var _ = Describe("An Application whose definition bookkeeping fails", func() {
	ctx := context.Background()

	It("ends the reconcile with an error when a used definition cannot be read", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "cd-definition-read-fails"}}
		Expect(k8sClient.Create(ctx, ns)).Should(Succeed())
		config := cdConfigMapDefinition("cd-read-fails-config")
		Expect(k8sClient.Create(ctx, config)).Should(Succeed())
		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns.Name}, Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "web", Type: config.Name,
				Properties: &runtime.RawExtension{Raw: []byte(`{"value":"one"}`)},
				Traits:     []common.ApplicationTrait{{Type: "cd-flaky-trait@v1"}}}}}}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)

		failing := cdReconcilerWith(&cdFaultyClient{Client: k8sClient, failGet: "cd-flaky-trait"})
		_, err := testutil.ReconcileOnceAfterFinalizer(failing, reconcile.Request{NamespacedName: key})
		Expect(err).Should(HaveOccurred())

		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).Should(Equal(common.ApplicationStarting))
		found := false
		for _, c := range app.Status.Conditions {
			found = found || strings.Contains(c.Message, errCDAPIServer.Error())
		}
		Expect(found).Should(BeTrue(), "the read failure is on the Application's status")
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns.Name, Name: "web"}, &corev1.ConfigMap{})).ShouldNot(Succeed(), "nothing is dispatched")

		Expect(k8sClient.Delete(ctx, app)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, config)).Should(Succeed())
	})

	It("still runs an addon's Application when releasing its definitions fails", func() {
		config := cdConfigMapDefinition("cd-release-fails-config")
		Expect(k8sClient.Create(ctx, config)).Should(Succeed())
		pending := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "cd-release-fails-route", Namespace: oam.SystemDefinitionNamespace,
			Labels: map[string]string{oam.LabelAddonPending: "addon-cd-release-fails"}}}
		Expect(k8sClient.Create(ctx, pending)).Should(Succeed())
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "addon-cd-release-fails", Namespace: oam.SystemDefinitionNamespace,
				Annotations: map[string]string{oam.AnnotationAddonPlan: "{not json"}},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "cd-release-fails-web", Type: config.Name,
				Properties: &runtime.RawExtension{Raw: []byte(`{"value":"one"}`)}}}}}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)

		failing := cdReconcilerWith(&cdFaultyClient{Client: k8sClient, failListLabel: oam.LabelAddonPending})
		_, err := testutil.ReconcileOnceAfterFinalizer(failing, reconcile.Request{NamespacedName: key})
		Expect(err).Should(MatchError(ContainSubstring(errCDAPIServer.Error())), "the failed release is retried")

		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))
		Expect(app.Annotations).ShouldNot(HaveKey(oam.AnnotationAddonInstalledVersion))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pending), pending)).Should(Succeed())
		Expect(pending.Labels).Should(HaveKeyWithValue(oam.LabelAddonPending, "addon-cd-release-fails"), "the release is retried on a later success")

		Expect(k8sClient.Delete(ctx, app)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, pending)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, config)).Should(Succeed())
	})
})
