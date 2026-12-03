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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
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

	It("watches only the registry ConfigMap", func() {
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		other := registryCM("other")
		other.Name = "something-else"
		cs := k8sfake.NewSimpleClientset(other)
		WatchRegistries(ctx, cs)
		Eventually(names(ctx, unusedReader{}), 5*time.Second, 20*time.Millisecond).Should(BeEmpty())
	})
})
