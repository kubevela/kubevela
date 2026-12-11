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
	"encoding/json"
	"fmt"

	"github.com/kubevela/pkg/util/compression"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
)

var _ = Describe("Test an application whose resource tracker is past the decode ceiling", func() {
	ctx := context.TODO()
	namespace := "tracker-ceiling-app"

	// A tracker past the ceiling stops the Application with Synced=False naming the flag. Once
	// the ceiling is raised and the tracker decodes again, the Application runs, and the stale
	// condition goes: Synced=False with the old message would say it is still stuck.
	It("clears Synced=False once the tracker decodes again", func() {
		zstdGate := string(features.ZstdResourceTracker)
		prev := utilfeature.DefaultMutableFeatureGate.Enabled(features.ZstdResourceTracker)
		Expect(utilfeature.DefaultMutableFeatureGate.Set(zstdGate + "=true")).Should(Succeed())
		DeferCleanup(func() {
			Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=%t", zstdGate, prev))).Should(Succeed())
		})
		DeferCleanup(v1beta1.SetMaxDecompressedSpecBytes, v1beta1.DefaultMaxDecompressedSpecBytes)

		createNamespaceAndNormalWorker(ctx, namespace)
		key := types.NamespacedName{Namespace: namespace, Name: "ceiling"}
		app := getApp(key.Name, namespace, "normal-worker")
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		_, err := testutil.ReconcileOnceAfterFinalizer(reconciler, ctrl.Request{NamespacedName: key})
		Expect(err).Should(Succeed())

		rt := &v1beta1.ResourceTracker{}
		Expect(k8sClient.Get(ctx, getTrackerKey(namespace, key.Name, "v1"), rt)).Should(Succeed())
		Expect(rt.Spec.Compression.Type).Should(Equal(compression.Zstd))
		Expect(rt.Spec.ManagedResources).ShouldNot(BeEmpty())
		plain, err := json.Marshal(rt.Spec.ManagedResources)
		Expect(err).Should(Succeed())

		Expect(v1beta1.SetMaxDecompressedSpecBytes(int64(len(plain) - 1))).Should(Succeed())
		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).Should(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		synced := app.Status.GetCondition(condition.TypeSynced)
		Expect(synced.Status).Should(Equal(corev1.ConditionFalse))
		Expect(synced.Message).Should(ContainSubstring("--max-decompressed-spec-bytes"))

		Expect(v1beta1.SetMaxDecompressedSpecBytes(v1beta1.DefaultMaxDecompressedSpecBytes)).Should(Succeed())
		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).Should(Succeed())
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		synced = app.Status.GetCondition(condition.TypeSynced)
		Expect(synced.Status).Should(Equal(corev1.ConditionTrue), "Synced: %s", synced.Message)
		Expect(synced.Reason).Should(Equal(condition.ReasonReconcileSuccess))
		Expect(synced.Message).Should(BeEmpty())
		Expect(app.Status.GetCondition(condition.TypeReady).Message).ShouldNot(ContainSubstring("--max-decompressed-spec-bytes"))
	})
})
