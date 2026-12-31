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
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

func toUnstructured(t *testing.T, obj runtime.Object) *unstructured.Unstructured {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	require.NoError(t, err)
	return &unstructured.Unstructured{Object: m}
}

// The hub writes as itself only the Components it signed for this Application and their
// payload Secrets; anything an Application's workflow could write itself is written as its
// requester, whatever it is named or labelled.
func TestOnlyTheHubsOwnObjectsAreWrittenAsItself(t *testing.T) {
	ctx := context.Background()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	keys := newRingKeys(priv)
	ring, err := keys.Ring(ctx)
	require.NoError(t, err)

	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "default"}}
	target := componentTarget{app: "shop", appNamespace: "default", component: "web", cluster: "local", namespace: "default"}
	component := func(target componentTarget, signed bool) *v1alpha1.Component {
		comp, _, err := componentPackage{target: target}.build(1)
		require.NoError(t, err)
		if signed {
			require.NoError(t, ring.Signer().Sign(comp))
		}
		return comp
	}
	signed := component(target, true)
	other := target
	other.app = "other"

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(signed.DeepCopy()).Build()
	h := &AppHandler{Client: cli, app: app, componentKeys: keys}

	payload := func(name string) *unstructured.Unstructured {
		s := &corev1.Secret{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: target.labels()}}
		return toUnstructured(t, s)
	}
	cm := toUnstructured(t, &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: signed.Name, Namespace: "default", Labels: target.labels()}})

	cases := map[string]struct {
		obj  *unstructured.Unstructured
		want bool
	}{
		"a Component the hub signed for this Application":      {toUnstructured(t, signed), true},
		"an unsigned Component labelled as this Application's": {toUnstructured(t, component(target, false)), false},
		"a Component the hub signed for another Application":   {toUnstructured(t, component(other, true)), false},
		"the payload Secret a signed Component names":          {payload(signed.Name + payloadSuffix), true},
		"a payload-named Secret no signed Component names":     {payload("web-payload"), false},
		"another kind named and labelled as a Component":       {cm, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, c.want, h.ownObject(ctx, c.obj))
		})
	}

	// A Component the hub did not sign gets no tombstone: its delete goes through.
	unsigned := toUnstructured(t, component(target, false))
	ready, err := h.tombstoneFirst(ctx, unsigned)
	require.NoError(t, err)
	require.True(t, ready)
	require.Empty(t, h.tombstoneWaits)

	// A payload this reconcile is about to write, before its Component exists.
	next := target
	next.component = "api"
	pending := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: next.name() + payloadSuffix, Namespace: "default"}}
	require.False(t, h.ownObject(ctx, payload(pending.Name)))
	h.notePayload(next.cluster, pending)
	require.True(t, h.ownObject(ctx, payload(pending.Name)))
}

var _ = Describe("Component dispatch identity", func() {
	ctx := context.Background()

	It("writes Components and their payloads as the hub, and signs in whom vela-agent applies as", func() {
		authenticateApplications(GinkgoT())
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.EnableComponentDispatch, true)
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).NotTo(HaveOccurred())

		ns := "dispatch-identity"
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).Should(SatisfyAny(BeNil(), &util.AlreadyExistMatcher{}))
		def := &v1beta1.ComponentDefinition{}
		defJSON, err := yaml.YAMLToJSON([]byte(dispatchConfigDefinition))
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal(defJSON, def)).To(Succeed())
		Expect(k8sClient.Create(ctx, def)).Should(SatisfyAny(BeNil(), &util.AlreadyExistMatcher{}))

		var mu sync.Mutex
		asUser := map[string]map[string]bool{}
		note := func(ctx context.Context, verb string, obj runtime.Object) {
			kind := obj.GetObjectKind().GroupVersionKind().Kind
			switch obj.(type) {
			case *v1alpha1.Component, *v1alpha1.ComponentList:
				kind = v1alpha1.ComponentKind
			case *corev1.Secret:
				kind = "Secret"
			}
			kind = strings.TrimSuffix(kind, "List")
			if kind != v1alpha1.ComponentKind && kind != "Secret" {
				return
			}
			who := "hub"
			if u, ok := request.UserFrom(ctx); ok && u != nil && u.GetName() != "" {
				who = u.GetName()
			}
			mu.Lock()
			if asUser[verb+" "+kind] == nil {
				asUser[verb+" "+kind] = map[string]bool{}
			}
			asUser[verb+" "+kind][who] = true
			mu.Unlock()
		}
		watcher, err := client.NewWithWatch(cfg, client.Options{Scheme: testScheme})
		Expect(err).NotTo(HaveOccurred())
		cli := interceptor.NewClient(watcher, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				note(ctx, "read", obj)
				return c.Get(ctx, key, obj, opts...)
			},
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				note(ctx, "read", list)
				return c.List(ctx, list, opts...)
			},
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				note(ctx, "write", obj)
				return c.Create(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				note(ctx, "write", obj)
				return c.Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				note(ctx, "write", obj)
				return c.Patch(ctx, obj, p, opts...)
			},
		})
		r := &Reconciler{Client: cli, Scheme: testScheme, Recorder: event.NewAPIRecorder(recorder), appRevisionLimit: appRevisionLimit}
		r.ComponentKeys = newRingKeys(priv)

		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns, Annotations: map[string]string{
				oam.AnnotationDispatch:            oam.DispatchComponent,
				oam.AnnotationApplicationUsername: "bob",
				oam.AnnotationApplicationGroup:    "kubevela:shop-devs",
			}},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
				Name: "web", Type: "dispatch-config", Properties: &runtime.RawExtension{Raw: []byte(`{"ready":"no"}`)},
			}}},
		}
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		_, err = testutil.ReconcileOnceAfterFinalizer(r, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
		Expect(err).NotTo(HaveOccurred())

		mu.Lock()
		hub := map[string]bool{"hub": true}
		Expect(asUser).To(HaveKeyWithValue("write "+v1alpha1.ComponentKind, hub))
		Expect(asUser).To(HaveKeyWithValue("write Secret", hub))
		for verb, who := range asUser {
			Expect(who).To(Equal(hub), "%s: the requester is no producer, and needs no access to the hub's keys, Components or payloads", verb)
		}
		mu.Unlock()
		comp := &v1alpha1.Component{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: componentName(ns, "shop", "web")}, comp)).To(Succeed())
		Expect(comp.Spec.Requester).To(Equal(&v1alpha1.ComponentRequester{User: "bob", Groups: []string{"kubevela:shop-devs"}}))
		ring, err := r.ComponentKeys.Ring(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(ring.Trusted().Verify(comp)).To(Succeed(), "the requester is signed with the rest of the spec")

		By("the tombstone carries the requester, so vela-agent collects as it too")
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		Eventually(func() bool {
			testutil.ReconcileOnce(r, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(comp), comp)).To(Succeed())
			return comp.Spec.Delete
		}, "15s", "100ms").Should(BeTrue())
		Expect(comp.Spec.Requester).To(Equal(&v1alpha1.ComponentRequester{User: "bob", Groups: []string{"kubevela:shop-devs"}}))
		Expect(ring.Trusted().Verify(comp)).To(Succeed())
	})
})
