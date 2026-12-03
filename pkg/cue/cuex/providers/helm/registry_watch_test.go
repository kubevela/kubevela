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

package helm

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/helmregistry"
)

// unusedReader fails every read, so a spec can tell that the watch answered instead.
type unusedReader struct{ client.Reader }

func (unusedReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errors.New("read directly instead of from the watch")
}

var _ = Describe("watching the Helm registries", func() {
	registryCM := func(names ...string) *corev1.ConfigMap {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: helmregistry.ConfigMapName},
			Data:       map[string]string{},
		}
		for _, n := range names {
			raw, err := json.Marshal(helmregistry.Registry{URL: "oci://" + n + ".example.com", Secret: helmregistry.SecretPrefix + n, Namespaces: []string{helmregistry.AllNamespaces}})
			Expect(err).NotTo(HaveOccurred())
			cm.Data[n] = string(raw)
		}
		return cm
	}
	names := func(ctx context.Context, direct client.Reader) func() []string {
		return func() []string {
			registries, err := listRegistries(ctx, direct)
			if err != nil {
				return []string{"error: " + err.Error()}
			}
			var out []string
			for _, r := range registries {
				out = append(out, r.Name)
			}
			return out
		}
	}
	AfterEach(stopRegistryWatch)

	It("reads the registries directly when no watch is running", func() {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		direct := fake.NewClientBuilder().WithScheme(scheme).WithObjects(registryCM("direct")).Build()
		Expect(names(context.Background(), direct)()).To(Equal([]string{"direct"}))
	})

	It("serves the registries from the watch and follows changes to them", func() {
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		cs := k8sfake.NewSimpleClientset(registryCM("a"))
		WatchRegistries(ctx, cs)
		direct := unusedReader{}
		Eventually(names(ctx, direct), 5*time.Second, 20*time.Millisecond).Should(Equal([]string{"a"}))

		By("A registry added to the ConfigMap shows up")
		_, err := cs.CoreV1().ConfigMaps(types.DefaultKubeVelaNS).Update(ctx, registryCM("a", "b"), metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())
		Eventually(names(ctx, direct), 5*time.Second, 20*time.Millisecond).Should(Equal([]string{"a", "b"}))

		By("Deleting the ConfigMap leaves no registries")
		Expect(cs.CoreV1().ConfigMaps(types.DefaultKubeVelaNS).Delete(ctx, helmregistry.ConfigMapName, metav1.DeleteOptions{})).To(Succeed())
		Eventually(names(ctx, direct), 5*time.Second, 20*time.Millisecond).Should(BeEmpty())
	})

	It("lists and watches only the registry ConfigMap", func() {
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		cs := k8sfake.NewSimpleClientset()
		var mu sync.Mutex
		var selectors []string
		record := func(action k8stesting.Action) (bool, runtime.Object, error) {
			mu.Lock()
			defer mu.Unlock()
			switch a := action.(type) {
			case k8stesting.ListAction:
				selectors = append(selectors, "list "+a.GetNamespace()+" "+a.GetListRestrictions().Fields.String())
			case k8stesting.WatchAction:
				selectors = append(selectors, "watch "+a.GetNamespace()+" "+a.GetWatchRestrictions().Fields.String())
			}
			return false, nil, nil
		}
		cs.PrependReactor("list", "configmaps", record)
		cs.PrependWatchReactor("configmaps", func(action k8stesting.Action) (bool, watch.Interface, error) {
			_, _, _ = record(action)
			return false, nil, nil
		})
		WatchRegistries(ctx, cs)
		want := types.DefaultKubeVelaNS + " metadata.name=" + helmregistry.ConfigMapName
		Eventually(func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), selectors...)
		}, 5*time.Second, 20*time.Millisecond).Should(ContainElements("list "+want, "watch "+want))
	})

	It("reads directly again once the watch ends", func() {
		ctx, cancel := context.WithCancel(context.Background())
		WatchRegistries(ctx, k8sfake.NewSimpleClientset(registryCM("watched")))
		Eventually(names(ctx, unusedReader{}), 5*time.Second, 20*time.Millisecond).Should(Equal([]string{"watched"}))
		cancel()

		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		direct := fake.NewClientBuilder().WithScheme(scheme).WithObjects(registryCM("direct")).Build()
		Eventually(names(context.Background(), direct), 5*time.Second, 20*time.Millisecond).Should(Equal([]string{"direct"}))
	})

	It("keeps a newer watch when an older one ends", func() {
		older, stopOlder := context.WithCancel(context.Background())
		WatchRegistries(older, k8sfake.NewSimpleClientset(registryCM("old")))
		newer, stopNewer := context.WithCancel(context.Background())
		DeferCleanup(stopNewer)
		WatchRegistries(newer, k8sfake.NewSimpleClientset(registryCM("new")))
		stopOlder()
		Eventually(names(newer, unusedReader{}), 5*time.Second, 20*time.Millisecond).Should(Equal([]string{"new"}))
		Consistently(names(newer, unusedReader{}), 300*time.Millisecond, 50*time.Millisecond).Should(Equal([]string{"new"}))
	})

	It("warns about unreadable registries once for each set of them", func() {
		DeferCleanup(func() { invalidRegistriesChanged(nil) })
		invalidRegistriesChanged(nil)
		Expect(invalidRegistriesChanged([]string{"broken"})).To(BeTrue())
		Expect(invalidRegistriesChanged([]string{"broken"})).To(BeFalse())
		Expect(invalidRegistriesChanged([]string{"broken", "other"})).To(BeTrue())
		invalidRegistriesChanged(nil)
		Expect(invalidRegistriesChanged([]string{"broken"})).To(BeTrue(), "a fixed and broken again entry warns again")
	})
})
