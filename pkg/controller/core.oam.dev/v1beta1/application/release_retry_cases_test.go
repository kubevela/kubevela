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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
)

// errNoEndpoints is what a patch returns while the controller's own webhook
// service has no ready endpoints.
var errNoEndpoints = errors.New(`failed calling webhook: no endpoints available for service "vela-core-webhook"`)

// releasePatchFailingClient fails every Patch of a TraitDefinition, which is
// the release of the pending trait below; everything else reaches the API
// server.
type releasePatchFailingClient struct {
	client.Client
}

func (c *releasePatchFailingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if _, ok := obj.(*v1beta1.TraitDefinition); ok {
		return errNoEndpoints
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

var _ = Describe("An addon's Application whose definition release fails", func() {
	ctx := context.Background()

	It("stays Running and ends the reconcile with the release error, so it is retried with backoff", func() {
		config := cdConfigMapDefinition("rr-release-retry-config")
		Expect(k8sClient.Create(ctx, config)).Should(Succeed())
		pending := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "rr-release-retry-route", Namespace: oam.SystemDefinitionNamespace,
			Labels: map[string]string{oam.LabelAddonPending: "addon-rr-release-retry"}}}
		Expect(k8sClient.Create(ctx, pending)).Should(Succeed())
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "addon-rr-release-retry", Namespace: oam.SystemDefinitionNamespace},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "rr-release-retry-web", Type: config.Name,
				Properties: &runtime.RawExtension{Raw: []byte(`{"value":"one"}`)}}}}}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)

		failing := cdReconcilerWith(&releasePatchFailingClient{Client: k8sClient})
		_, err := testutil.ReconcileOnceAfterFinalizer(failing, reconcile.Request{NamespacedName: key})
		Expect(err).Should(MatchError(ContainSubstring("no endpoints available")), "a failed release is retried, not left to the resync")

		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning), "the Application itself is fine")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pending), pending)).Should(Succeed())
		Expect(pending.Labels).Should(HaveKeyWithValue(oam.LabelAddonPending, "addon-rr-release-retry"))

		healthy := cdReconcilerWith(k8sClient)
		_, err = healthy.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).ShouldNot(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pending), pending)).Should(Succeed())
		Expect(pending.Labels).ShouldNot(HaveKey(oam.LabelAddonPending), "the retry releases it")
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))

		Expect(k8sClient.Delete(ctx, app)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, pending)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, config)).Should(Succeed())
	})
})
