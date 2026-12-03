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

package appkeeper

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	velacommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

var _ = Describe("NewWithCurrent", func() {
	ctx := context.Background()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "ns", UID: types.UID("uid"), Generation: 4}}
	tracker := func(name string, gen int64, resource string) *v1beta1.ResourceTracker {
		rt := &v1beta1.ResourceTracker{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{
			oam.LabelAppName: "app", oam.LabelAppNamespace: "ns", oam.LabelAppUID: "uid",
		}}}
		rt.Spec.Type = v1beta1.ResourceTrackerTypeVersioned
		rt.Spec.ApplicationGeneration = gen
		rt.Spec.ManagedResources = []v1beta1.ManagedResource{{ClusterObjectReference: common.ClusterObjectReference{
			ObjectReference: corev1.ObjectReference{APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: resource},
		}}}
		return rt
	}

	It("keeps the tracker it was given current when the list returns a stale copy", func() {
		// The cache still has the tracker at generation 2, before it was moved to the app's 4.
		stale := tracker("app-v2-ns", 2, "cfg")
		cli := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(stale).Build()
		plain, err := New(ctx, cli, app)
		Expect(err).To(Succeed())
		Expect(plain.GetAppliedResources()).To(BeEmpty(), "the stale copy does not read as current")

		moved := stale.DeepCopy()
		moved.Spec.ApplicationGeneration = 4
		keeper, err := NewWithCurrent(ctx, cli, app, moved)
		Expect(err).To(Succeed())
		Expect(keeper.GetAppliedResources()).To(HaveLen(1))
		Expect(keeper.GetAppliedResources()[0].Name).To(Equal("cfg"))

		By("The stale copy is not left in history, where GC would delete it")
		older := tracker("app-v1-ns", 1, "old")
		cli = fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(stale.DeepCopy(), older).Build()
		owner := &withCurrentTracker{applicationTracked: NewAppResourceTracker(app).(*applicationTracked), current: moved}
		trackers, err := owner.LoadTrackers(ctx, cli)
		Expect(err).To(Succeed())
		Expect(trackers.Current.Name).To(Equal("app-v2-ns"))
		Expect(trackers.Current.Spec.ApplicationGeneration).To(BeEquivalentTo(4))
		Expect(trackers.History).To(HaveLen(1))
		Expect(trackers.History[0].Name).To(Equal("app-v1-ns"))
	})

	It("refuses when another tracker reads as current", func() {
		cli := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(tracker("app-v2-ns", 2, "cfg"), tracker("app-v4-ns", 4, "other")).Build()
		moved := tracker("app-v2-ns", 4, "cfg")
		_, err := NewWithCurrent(ctx, cli, app, moved)
		Expect(err).To(MatchError(ContainSubstring("resourcetracker app-v4-ns is current, not app-v2-ns")))
	})
})
