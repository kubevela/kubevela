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

package resourcekeeper

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kubevela/pkg/util/compression"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// These run against an API server because the failure needs one: a client decodes the server's
// response to a write into the object it wrote, and the fake client does not, so a tracker that
// crosses the decode ceiling on write reads back there as if nothing happened.
var _ = Describe("ResourceTrackers at the decompressed spec ceiling", func() {
	// ceiling is low enough that a few ConfigMaps of ceilingCMBytes each cross it.
	const ceiling = 64 << 10
	const ceilingCMBytes = 8 << 10

	BeforeEach(func() {
		prev := resourcetracker.CurrentConfig()
		cfg := prev
		cfg.Compression = func() compression.Type { return compression.Zstd }
		resourcetracker.Configure(cfg)
		DeferCleanup(resourcetracker.Configure, prev)
		Expect(v1beta1.SetMaxDecompressedSpecBytes(ceiling)).Should(Succeed())
		DeferCleanup(v1beta1.SetMaxDecompressedSpecBytes, v1beta1.DefaultMaxDecompressedSpecBytes)
	})

	app := func(name string, generation int64) *v1beta1.Application {
		return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name + "-uid"), Generation: generation}}
	}
	configMaps := func(app, prefix string, n int) []*unstructured.Unstructured {
		var cms []*unstructured.Unstructured
		for i := 0; i < n; i++ {
			cm := renderedConfigMap(app, fmt.Sprintf("%s-%d", prefix, i))
			// Distinct per ConfigMap, so the records do not compress to nothing, and about
			// ceilingCMBytes each: the token repeated is sized by its own length.
			token := fmt.Sprintf("%s%d", prefix, i)
			v := strings.Repeat(token, ceilingCMBytes/len(token))
			Expect(len(v)).Should(BeNumerically(">", ceilingCMBytes-len(token)))
			Expect(len(v)).Should(BeNumerically("<=", ceilingCMBytes))
			Expect(unstructured.SetNestedField(cm.Object, v, "data", "v")).Should(Succeed())
			cms = append(cms, cm)
		}
		return cms
	}
	existing := func(cms []*unstructured.Unstructured) (n int) {
		for _, cm := range cms {
			err := testClient.Get(context.Background(), client.ObjectKeyFromObject(cm), &corev1.ConfigMap{})
			if err == nil {
				n++
			} else {
				Expect(kerrors.IsNotFound(err)).Should(BeTrue())
			}
		}
		return n
	}
	cleanup := func(name string, cms []*unstructured.Unstructured) {
		DeferCleanup(func() {
			ctx := context.Background()
			for _, cm := range cms {
				_ = testClient.Delete(ctx, cm)
			}
			rts := &v1beta1.ResourceTrackerList{}
			Expect(testClient.List(ctx, rts, client.MatchingLabels{oam.LabelAppName: name})).Should(Succeed())
			for i := range rts.Items {
				rt := &rts.Items[i]
				rt.SetFinalizers(nil)
				_ = testClient.Update(ctx, rt)
				_ = testClient.Delete(ctx, rt)
			}
		})
	}

	// Jerrin's reproduction: generation 1 records a few ConfigMaps, generation 2 renders the same
	// ones and more, which pushes its tracker past the ceiling. Without the refusal the write
	// succeeded, the response read back as a tracker recording nothing, dispatch reported success,
	// and the garbage collection that follows a successful dispatch deleted generation 1's
	// ConfigMaps although generation 2 renders them.
	It("refuses to record a tracker past the ceiling, so generation 1's resources are kept", func() {
		ctx := context.Background()
		const name = "rt-ceiling"
		gen1 := configMaps(name, "g1", 3)
		gen2 := append(configMaps(name, "g1", 3), configMaps(name, "g2", 8)...)
		cleanup(name, gen2)

		k1, err := newAppKeeper(ctx, testClient, app(name, 1), Policies{})
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())
		_, _, err = k1.GarbageCollect(ctx)
		Expect(err).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(3))

		k2, err := newAppKeeper(ctx, testClient, app(name, 2), Policies{})
		Expect(err).Should(Succeed())
		err = k2.Dispatch(ctx, gen2, nil)
		if err == nil {
			// What the controller does once a dispatch succeeds.
			_, _, _ = k2.GarbageCollect(ctx)
		}
		Expect(existing(gen1)).Should(Equal(3), "generation 1's ConfigMaps are kept")
		Expect(err).Should(HaveOccurred())
		Expect(err.Error()).Should(ContainSubstring("--max-decompressed-spec-bytes"))
		Expect(err.Error()).Should(ContainSubstring(fmt.Sprintf("more than the %d bytes", ceiling)))
		Expect(existing(gen2[3:])).Should(Equal(0), "a refused record dispatches nothing")

		// The refused tracker was not written, and the stored generation-1 tracker still
		// decodes with its records.
		rts := &v1beta1.ResourceTrackerList{}
		Expect(testClient.List(ctx, rts, client.MatchingLabels{oam.LabelAppName: name})).Should(Succeed())
		for _, rt := range rts.Items {
			Expect(rt.Spec.DecodeError()).Should(Succeed(), rt.Name)
			if rt.Spec.Type == v1beta1.ResourceTrackerTypeVersioned && rt.Spec.ApplicationGeneration == 1 {
				Expect(rt.Spec.ManagedResources).Should(HaveLen(3))
			}
			if rt.Spec.Type == v1beta1.ResourceTrackerTypeVersioned && rt.Spec.ApplicationGeneration == 2 {
				Expect(rt.Spec.ManagedResources).Should(BeEmpty())
			}
		}

		// Raising the ceiling lets the same generation through.
		Expect(v1beta1.SetMaxDecompressedSpecBytes(4 * ceiling)).Should(Succeed())
		k2, err = newAppKeeper(ctx, testClient, app(name, 2), Policies{})
		Expect(err).Should(Succeed())
		Expect(k2.Dispatch(ctx, gen2, nil)).Should(Succeed())
		_, _, err = k2.GarbageCollect(ctx)
		Expect(err).Should(Succeed())
		Expect(existing(gen2)).Should(Equal(len(gen2)))
	})

	// A write the refusal lets through (the ceiling it checked against changed before the
	// response was decoded, as it may between two controllers) still fails when the response
	// cannot be decoded, rather than leaving the keeper with a tracker that records nothing.
	It("fails a write whose response reads back undecodable", func() {
		ctx := context.Background()
		const name = "rt-ceiling-readback"
		gen1 := configMaps(name, "g1", 3)
		cleanup(name, gen1)

		c, err := client.NewWithWatch(testEnv.Config, client.Options{Scheme: common.Scheme})
		Expect(err).Should(Succeed())
		cli := interceptor.NewClient(c, interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if _, ok := obj.(*v1beta1.ResourceTracker); ok {
					Expect(v1beta1.SetMaxDecompressedSpecBytes(1024)).Should(Succeed())
				}
				return c.Update(ctx, obj, opts...)
			},
		})
		k1, err := newAppKeeper(ctx, cli, app(name, 1), Policies{})
		Expect(err).Should(Succeed())
		err = k1.Dispatch(ctx, gen1, nil)
		Expect(err).Should(HaveOccurred())
		Expect(err.Error()).Should(ContainSubstring("more than 1024 bytes"))
		Expect(err.Error()).Should(ContainSubstring("--max-decompressed-spec-bytes"))
		Expect(existing(gen1)).Should(Equal(0), "nothing is applied after a failed record")
	})

	// The owner-label migration patches a tracker that lacks the labels in place, so a patched
	// tracker whose response cannot be decoded (the ceiling lowered between the read and the
	// write) fails the load, rather than leaving the keeper with a tracker that records nothing.
	It("fails to load when a tracker patched with its owner labels reads back undecodable", func() {
		ctx := context.Background()
		const name = "rt-ceiling-label-patch"
		gen1 := configMaps(name, "g1", 3)
		cleanup(name, gen1)

		k1, err := newAppKeeper(ctx, testClient, app(name, 1), Policies{})
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())

		// Strip the owner labels, as a tracker written before they existed lacks them.
		rts := &v1beta1.ResourceTrackerList{}
		Expect(testClient.List(ctx, rts, client.MatchingLabels{oam.LabelAppName: name})).Should(Succeed())
		Expect(rts.Items).ShouldNot(BeEmpty())
		for i := range rts.Items {
			rt := &rts.Items[i]
			Expect(rt.GetLabels()).Should(HaveKey(oam.LabelOwnerUID))
			patch := client.MergeFrom(rt.DeepCopy())
			labels := rt.GetLabels()
			delete(labels, oam.LabelOwnerUID)
			rt.SetLabels(labels)
			Expect(testClient.Patch(ctx, rt, patch)).Should(Succeed())
		}

		c, err := client.NewWithWatch(testEnv.Config, client.Options{Scheme: common.Scheme})
		Expect(err).Should(Succeed())
		var patched int
		cli := interceptor.NewClient(c, interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, ok := obj.(*v1beta1.ResourceTracker); ok {
					patched++
					Expect(v1beta1.SetMaxDecompressedSpecBytes(1024)).Should(Succeed())
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		_, err = newAppKeeper(ctx, cli, app(name, 1), Policies{})
		Expect(patched).Should(BeNumerically(">", 0), "the owner labels were added with a patch")
		Expect(err).Should(HaveOccurred())
		Expect(err.Error()).Should(ContainSubstring("more than 1024 bytes"))
		Expect(err.Error()).Should(ContainSubstring("--max-decompressed-spec-bytes"))
		Expect(existing(gen1)).Should(Equal(3), "a failed load deletes nothing")
	})

	// What the controller passes for the garbage collection that follows a run it does not
	// collect outdated trackers for (a failed, suspended or still-running workflow).
	failedRunGC := func(k ResourceKeeper) error {
		_, _, err := k.GarbageCollect(WithFailedRun(context.Background(), true),
			DisableMarkStageGCOption{}, DisableGCComponentRevisionOption{}, DisableLegacyGCOption{}, DisableRevisionGCOption{})
		return err
	}
	continueOnFailure := Policies{GarbageCollect: &v1alpha1.GarbageCollectPolicySpec{ContinueOnFailure: true}}
	tracker := func(name string) *v1beta1.ResourceTracker {
		rt := &v1beta1.ResourceTracker{}
		Expect(testClient.Get(context.Background(), client.ObjectKey{Name: name}, rt)).Should(Succeed())
		return rt
	}

	// Jerrin's reproduction with a garbage-collect policy that sets continueOnFailure: the refused
	// record leaves the generation-2 tracker recording nothing, the workflow fails, and the
	// garbage collection of a failed run marks the generation-1 tracker and deletes what only it
	// records, which is everything generation 1 deployed.
	It("keeps generation 1 when the failed run's record was refused, under continueOnFailure", func() {
		ctx := context.Background()
		const name = "rt-ceiling-cof"
		gen1 := configMaps(name, "g1", 3)
		gen2 := append(configMaps(name, "g1", 3), configMaps(name, "g2", 8)...)
		cleanup(name, gen2)

		k1, err := newAppKeeper(ctx, testClient, app(name, 1), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())
		_, _, err = k1.GarbageCollect(ctx)
		Expect(err).Should(Succeed())

		k2, err := newAppKeeper(ctx, testClient, app(name, 2), continueOnFailure)
		Expect(err).Should(Succeed())
		err = k2.Dispatch(ctx, gen2, nil)
		Expect(err).Should(HaveOccurred())
		Expect(errors.As(err, new(*resourcetracker.RecordRefusedError))).Should(BeTrue(), "the refusal is typed: %v", err)
		Expect(failedRunGC(k2)).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(3), "generation 1's ConfigMaps are kept")
		Expect(tracker(name+"-v1-default").GetDeletionTimestamp()).Should(BeNil(), "the generation-1 tracker is not marked")
		Expect(tracker(name + "-v2-default").GetAnnotations()).Should(HaveKey(oam.AnnotationRecordRefused))

		// A later reconcile of the failed workflow loads the trackers again and collects again.
		k2, err = newAppKeeper(ctx, testClient, app(name, 2), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(failedRunGC(k2)).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(3), "generation 1's ConfigMaps are kept on every failed-run collection")

		// Deleting the Application deletes what it recorded: the refused generation-2 resources
		// were never applied, so nothing is left behind.
		deleting := app(name, 2)
		deleting.DeletionTimestamp = &metav1.Time{Time: metav1.Now().Time}
		// Each pass is a reconcile, with the trackers loaded again.
		Eventually(func(g Gomega) {
			kd, err := newAppKeeper(ctx, testClient, deleting, continueOnFailure)
			g.Expect(err).Should(Succeed())
			finished, _, err := kd.GarbageCollect(ctx)
			g.Expect(err).Should(Succeed())
			g.Expect(finished).Should(BeTrue())
		}).Should(Succeed())
		Expect(existing(gen2)).Should(Equal(0))
	})

	// The note is written with its own patch, which can fail. The collection in the same
	// reconcile sees the note in memory; the reconciles after it load the tracker without it, so
	// the owner keeps the refusal with the run's state (for an Application, a condition written
	// with its workflow's status) and passes it on (WithRecordRefused).
	It("keeps generation 1 when the refusal could not be noted on the tracker, under continueOnFailure", func() {
		ctx := context.Background()
		const name = "rt-ceiling-cof-unnoted"
		gen1 := configMaps(name, "g1", 3)
		step1 := configMaps(name, "g1", 1)
		step2 := append(configMaps(name, "g1", 3)[1:], configMaps(name, "g2", 8)...)
		cleanup(name, append(gen1, step2...))

		k1, err := newAppKeeper(ctx, testClient, app(name, 1), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())

		c, err := client.NewWithWatch(testEnv.Config, client.Options{Scheme: common.Scheme})
		Expect(err).Should(Succeed())
		noPatch := interceptor.NewClient(c, interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, ok := obj.(*v1beta1.ResourceTracker); ok {
					return errors.New("injected patch failure")
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		k2, err := newAppKeeper(ctx, noPatch, app(name, 2), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(k2.Dispatch(ctx, step1, nil)).Should(Succeed())
		err = k2.Dispatch(ctx, step2, nil)
		Expect(err).Should(HaveOccurred())
		Expect(errors.As(err, new(*resourcetracker.RecordRefusedError))).Should(BeTrue(), "the refusal is typed: %v", err)
		Expect(err.Error()).Should(ContainSubstring("injected patch failure"))
		Expect(failedRunGC(k2)).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(3), "generation 1's ConfigMaps are kept in the same reconcile")
		Expect(tracker(name + "-v2-default").GetAnnotations()).ShouldNot(HaveKey(oam.AnnotationRecordRefused))

		// A later reconcile of the failed workflow loads the trackers again, without the note.
		for range 2 {
			k2, err = newAppKeeper(ctx, testClient, app(name, 2), continueOnFailure)
			Expect(err).Should(Succeed())
			_, _, err = k2.GarbageCollect(WithRecordRefused(WithFailedRun(ctx, true), true),
				DisableMarkStageGCOption{}, DisableGCComponentRevisionOption{}, DisableLegacyGCOption{}, DisableRevisionGCOption{})
			Expect(err).Should(Succeed())
			Expect(existing(gen1)).Should(Equal(3), "generation 1's ConfigMaps are kept on every failed-run collection")
			Expect(tracker(name+"-v1-default").GetDeletionTimestamp()).Should(BeNil(), "the generation-1 tracker is not marked")
		}
	})

	// The refusal may come after a step of the same run recorded its own resources, so the
	// current tracker records something, but not all generation 2 dispatched. Generation 1 is kept
	// until a record of the generation is accepted again.
	It("keeps generation 1 when a later step's record was refused, under continueOnFailure", func() {
		ctx := context.Background()
		const name = "rt-ceiling-cof-step"
		gen1 := configMaps(name, "g1", 3)
		step1 := configMaps(name, "g1", 1)
		step2 := append(configMaps(name, "g1", 3)[1:], configMaps(name, "g2", 8)...)
		cleanup(name, append(gen1, step2...))

		k1, err := newAppKeeper(ctx, testClient, app(name, 1), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())

		k2, err := newAppKeeper(ctx, testClient, app(name, 2), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(k2.Dispatch(ctx, step1, nil)).Should(Succeed())
		Expect(k2.Dispatch(ctx, step2, nil)).Should(HaveOccurred())
		Expect(failedRunGC(k2)).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(3), "generation 1's ConfigMaps are kept")
		Expect(tracker(name + "-v1-default").GetDeletionTimestamp()).Should(BeNil())

		// Raised, the step records. The note stays with the generation's tracker, so a failed
		// run of this generation still collects nothing older, while a successful run collects
		// the generation-1 tracker as before (generation 2 records all it held, so nothing is
		// deleted).
		Expect(v1beta1.SetMaxDecompressedSpecBytes(4 * ceiling)).Should(Succeed())
		k2, err = newAppKeeper(ctx, testClient, app(name, 2), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(k2.Dispatch(ctx, step1, nil)).Should(Succeed())
		Expect(k2.Dispatch(ctx, step2, nil)).Should(Succeed())
		Expect(failedRunGC(k2)).Should(Succeed())
		Expect(tracker(name + "-v1-default").GetDeletionTimestamp()).Should(BeNil())
		_, _, err = k2.GarbageCollect(ctx)
		Expect(err).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(len(gen1)))
		Expect(existing(step2)).Should(Equal(len(step2)))
		err = testClient.Get(ctx, client.ObjectKey{Name: name + "-v1-default"}, &v1beta1.ResourceTracker{})
		Expect(kerrors.IsNotFound(err)).Should(BeTrue(), "the generation-1 tracker is collected: %v", err)
	})

	// A refusal by the root tracker (resources kept until the Application is deleted) is noted
	// on the current tracker too: the versioned resources of the same dispatch were not recorded.
	It("keeps generation 1 when the root tracker's record was refused, under continueOnFailure", func() {
		ctx := context.Background()
		const name = "rt-ceiling-cof-root"
		gen1 := configMaps(name, "g1", 3)
		step1 := configMaps(name, "g1", 1)
		rooted := configMaps(name, "g2", 8)
		step2 := append(configMaps(name, "g1", 3)[1:], rooted...)
		cleanup(name, append(gen1, rooted...))
		policies := Policies{GarbageCollect: &v1alpha1.GarbageCollectPolicySpec{ContinueOnFailure: true}}
		for _, cm := range rooted {
			policies.GarbageCollect.Rules = append(policies.GarbageCollect.Rules, v1alpha1.GarbageCollectPolicyRule{
				Selector: v1alpha1.ResourcePolicyRuleSelector{ResourceNames: []string{cm.GetName()}},
				Strategy: v1alpha1.GarbageCollectStrategyOnAppDelete,
			})
		}

		k1, err := newAppKeeper(ctx, testClient, app(name, 1), policies)
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())

		k2, err := newAppKeeper(ctx, testClient, app(name, 2), policies)
		Expect(err).Should(Succeed())
		Expect(k2.Dispatch(ctx, step1, nil)).Should(Succeed())
		err = k2.Dispatch(ctx, step2, nil)
		Expect(err).Should(HaveOccurred())
		Expect(err.Error()).Should(ContainSubstring("ResourceTracker " + name + "-default would record"))
		Expect(tracker(name + "-v2-default").GetAnnotations()).Should(HaveKey(oam.AnnotationRecordRefused))
		Expect(failedRunGC(k2)).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(3), "generation 1's ConfigMaps are kept")
	})

	// A failed run that recorded nothing for its generation (it failed before any dispatch) has
	// no record to tell what the generation keeps, so it collects no older generation.
	It("keeps generation 1 when the failed run recorded nothing, under continueOnFailure", func() {
		ctx := context.Background()
		const name = "rt-ceiling-cof-none"
		gen1 := configMaps(name, "g1", 3)
		cleanup(name, gen1)

		k1, err := newAppKeeper(ctx, testClient, app(name, 1), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())

		k2, err := newAppKeeper(ctx, testClient, app(name, 2), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(failedRunGC(k2)).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(3))
		Expect(tracker(name + "-v1-default").GetDeletionTimestamp()).Should(BeNil())
	})

	// Deleting an Application whose tracker is past the ceiling deletes nothing until the ceiling
	// is raised, then deletes everything.
	It("deletes nothing for a deleted Application while a tracker cannot be decoded", func() {
		ctx := context.Background()
		const name = "rt-ceiling-delete"
		gen1 := configMaps(name, "g1", 11)
		cleanup(name, gen1)

		Expect(v1beta1.SetMaxDecompressedSpecBytes(4 * ceiling)).Should(Succeed())
		k1, err := newAppKeeper(ctx, testClient, app(name, 1), continueOnFailure)
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())

		Expect(v1beta1.SetMaxDecompressedSpecBytes(ceiling)).Should(Succeed())
		deleting := app(name, 1)
		deleting.DeletionTimestamp = &metav1.Time{Time: metav1.Now().Time}
		kd, err := newAppKeeper(ctx, testClient, deleting, continueOnFailure)
		Expect(err).Should(Succeed())
		_, _, err = kd.GarbageCollect(ctx)
		Expect(err).Should(HaveOccurred())
		Expect(err.Error()).Should(ContainSubstring("--max-decompressed-spec-bytes"))
		Expect(existing(gen1)).Should(Equal(len(gen1)))
		Expect(tracker(name + "-v1-default").GetDeletionTimestamp()).Should(BeNil())

		Expect(v1beta1.SetMaxDecompressedSpecBytes(4 * ceiling)).Should(Succeed())
		Eventually(func(g Gomega) {
			kd, err := newAppKeeper(ctx, testClient, deleting, continueOnFailure)
			g.Expect(err).Should(Succeed())
			finished, _, err := kd.GarbageCollect(ctx)
			g.Expect(err).Should(Succeed())
			g.Expect(finished).Should(BeTrue())
		}).Should(Succeed())
		Expect(existing(gen1)).Should(Equal(0))
	})

	// A tracker already past the ceiling (written before it, or before it was lowered) stops
	// garbage collection before anything is deleted: read as a tracker recording nothing, the
	// current one would let every resource only older ones record be deleted.
	It("stops garbage collection on a tracker that cannot be decoded", func() {
		ctx := context.Background()
		const name = "rt-ceiling-gc"
		gen1 := configMaps(name, "g1", 3)
		gen2 := append(configMaps(name, "g1", 3), configMaps(name, "g2", 8)...)
		cleanup(name, gen2)

		Expect(v1beta1.SetMaxDecompressedSpecBytes(4 * ceiling)).Should(Succeed())
		k1, err := newAppKeeper(ctx, testClient, app(name, 1), Policies{})
		Expect(err).Should(Succeed())
		Expect(k1.Dispatch(ctx, gen1, nil)).Should(Succeed())
		k2, err := newAppKeeper(ctx, testClient, app(name, 2), Policies{})
		Expect(err).Should(Succeed())
		Expect(k2.Dispatch(ctx, gen2, nil)).Should(Succeed())

		// The test owner's LoadTrackers does not check the trackers, so this reaches the
		// garbage collector's own check.
		Expect(v1beta1.SetMaxDecompressedSpecBytes(ceiling)).Should(Succeed())
		k2, err = newAppKeeper(ctx, testClient, app(name, 2), Policies{})
		Expect(err).Should(Succeed())
		_, _, err = k2.GarbageCollect(ctx)
		Expect(err).Should(HaveOccurred())
		Expect(err.Error()).Should(ContainSubstring(fmt.Sprintf("more than %d bytes", ceiling)))
		Expect(err.Error()).Should(ContainSubstring("--max-decompressed-spec-bytes"))
		Expect(existing(gen2)).Should(Equal(len(gen2)))
		rt := &v1beta1.ResourceTracker{}
		Expect(testClient.Get(ctx, client.ObjectKey{Name: name + "-v1-default"}, rt)).Should(Succeed())
		Expect(rt.GetDeletionTimestamp()).Should(BeNil(), "the generation-1 tracker is not marked")
	})
})
