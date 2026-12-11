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

package signature

import (
	"context"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// A fake client gives every item of a metadata list the kind of what was listed; an API server
// does not. These specs sign again through a client of a real one.
var _ = Describe("Signing again through an API server", Ordered, func() {
	var (
		ctx     = context.Background()
		testEnv *envtest.Environment
		cli     client.Client
	)

	BeforeAll(func() {
		testEnv = &envtest.Environment{
			ControlPlaneStartTimeout: time.Minute,
			ControlPlaneStopTimeout:  time.Minute,
			CRDDirectoryPaths:        []string{filepath.Join("..", "..", "..", "charts", "vela-core", "crds")},
		}
		cfg, err := testEnv.Start()
		Expect(err).NotTo(HaveOccurred())
		cli, err = client.New(cfg, client.Options{Scheme: newScheme()})
		Expect(err).NotTo(HaveOccurred())
		for _, namespace := range []string{systemNamespace, "team-a"} {
			Expect(cli.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).To(Succeed())
		}
	})

	AfterAll(func() {
		Expect(testEnv.Stop()).To(Succeed())
	})

	It("signs with the new key what a key without a process signed, and forgets that key", func() {
		old, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(old.Publish(ctx)).To(Succeed())

		names := []string{"one", "two", "three"}
		for _, name := range names {
			meta := stamped()
			meta.Name = name
			sign(old, meta)
			Expect(cli.Create(ctx, &v1beta1.Application{ObjectMeta: *meta,
				Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{}}})).To(Succeed())
		}

		at := time.Now().Add(2 * KeyRetention)
		restarted, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		restarted.now = func() time.Time { return at }
		Expect(restarted.Publish(ctx)).To(Succeed())
		Expect(restarted.Resign(ctx)).To(Succeed())

		for _, name := range names {
			app := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: name}, app)).To(Succeed())
			Expect(app.Annotations[oam.AnnotationApplicationIdentitySignature]).To(HavePrefix(restarted.keyID+"."), name)
			Expect(restarted.Verify(ctx, &app.ObjectMeta)).To(BeTrue(), name)
		}
		keys := &corev1.ConfigMap{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: KeysConfigMapName}, keys)).To(Succeed())
		Expect(keys.Data).To(HaveKey(restarted.keyID))
		Expect(keys.Data).NotTo(HaveKey(old.keyID))
	})

	// The webhook signs the spec of the request as it decodes it; the controller checks the spec
	// it reads back. Here the API server stands between the two, with what it does to the JSON:
	// unknown fields pruned, numbers and key order its own, nulls of typed fields dropped.
	It("keeps a signed spec verifying after the round trip through the API server", func() {
		keyring, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring.Publish(ctx)).To(Succeed())

		request := []byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"Application",
			"metadata":{"name":"round-trip","namespace":"team-a"},
			"spec":{"policies":[],"unknownField":{"x":1},"components":[{"type":"webservice","name":"web",
				"traits":null,"dependsOn":[],
				"properties":{"ports":[{"protocol":"TCP","port":80.0}],"image":"nginx","replicas":1e1,
					"enabled":false,"empty":[],"nothing":null,"big":9007199254740993,"ratio":0.50,
					"nested":{"z":{"b":2,"a":1},"a":"<&>"}}}],
				"workflow":{"steps":[{"type":"deploy","name":"deploy","properties":{"policies":["b","a"],"parallelism":5}}]}}}`)
		// As the webhook's admission.Decoder decodes the request.
		obj, _, err := serializer.NewCodecFactory(newScheme()).UniversalDeserializer().Decode(request, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		admitted := obj.(*v1beta1.Application)
		metav1.SetMetaDataAnnotation(&admitted.ObjectMeta, oam.AnnotationApplicationUsername, "alice")
		metav1.SetMetaDataAnnotation(&admitted.ObjectMeta, oam.AnnotationApplicationGroup, "kubevela:team-a")
		keyring.Sign(&admitted.ObjectMeta, &admitted.Spec, "")

		// What reaches the API server is the request with the webhook's annotations patched in.
		u := &unstructured.Unstructured{}
		Expect(u.UnmarshalJSON(request)).To(Succeed())
		u.SetAnnotations(admitted.Annotations)
		Expect(cli.Create(ctx, u)).To(Succeed())

		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "round-trip"}, got)).To(Succeed())
		Expect(got.UID).NotTo(BeEmpty())
		Expect(Bound(got)).To(Succeed())
		Expect(keyring.VerifyApplication(ctx, got)).To(BeTrue())

		// The controller writes the whole object back (a finalizer, say), from its Go types.
		got.Finalizers = append(got.Finalizers, "app.oam.dev/resource-tracker-finalizer")
		Expect(cli.Update(ctx, got)).To(Succeed())
		// Someone edits a label with a merge patch.
		patch := client.MergeFrom(got.DeepCopy())
		got.Labels = map[string]string{"team": "a"}
		Expect(cli.Patch(ctx, got, patch)).To(Succeed())
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(got), got)).To(Succeed())
		Expect(keyring.VerifyApplication(ctx, got)).To(BeTrue())

		// The leader binds the UID, through the API server.
		at := time.Now().Add(2 * HolderTimeout)
		leader, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		leader.now = func() time.Time { return at }
		Expect(leader.Publish(ctx)).To(Succeed())
		Expect(leader.Resign(ctx)).To(Succeed())
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(got), got)).To(Succeed())
		_, c, _, ok := signedWith(&got.ObjectMeta)
		Expect(ok).To(BeTrue())
		Expect(c.UID).To(Equal(string(got.UID)))
		Expect(leader.VerifyApplication(ctx, got)).To(BeTrue())

		// A spec change written straight to the API server, past any webhook, unbinds it.
		got.Spec.Components[0].Properties.Raw = []byte(`{"image":"attacker/miner"}`)
		Expect(cli.Update(ctx, got)).To(Succeed())
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(got), got)).To(Succeed())
		Expect(leader.VerifyApplication(ctx, got)).To(BeFalse())
	})

	// The API server decodes the numbers in a custom resource as int64 when they fit and as
	// float64 otherwise, and stores them so. Integers past int64 that differ only beyond float64
	// precision are then stored alike, and so they digest alike: a digest of the number as written
	// would not match the spec as stored, and the signature would never hold.
	It("keeps a spec with integers past int64 verifying, and digests it as the API server stores it", func() {
		keyring, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring.Publish(ctx)).To(Succeed())

		written := func(name, number string) []byte {
			return []byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"Application",
				"metadata":{"name":"` + name + `","namespace":"team-a"},
				"spec":{"components":[{"type":"webservice","name":"web","properties":{"n":` + number + `}}]}}`)
		}
		stored := func(name, number string) *v1beta1.Application {
			request := written(name, number)
			obj, _, err := serializer.NewCodecFactory(newScheme()).UniversalDeserializer().Decode(request, nil, nil)
			Expect(err).NotTo(HaveOccurred())
			admitted := obj.(*v1beta1.Application)
			metav1.SetMetaDataAnnotation(&admitted.ObjectMeta, oam.AnnotationApplicationUsername, "alice")
			keyring.Sign(&admitted.ObjectMeta, &admitted.Spec, "")
			u := &unstructured.Unstructured{}
			Expect(u.UnmarshalJSON(request)).To(Succeed())
			u.SetAnnotations(admitted.Annotations)
			Expect(cli.Create(ctx, u)).To(Succeed())
			got := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: name}, got)).To(Succeed())
			Expect(Bound(got)).To(Succeed(), number)
			Expect(keyring.VerifyApplication(ctx, got)).To(BeTrue(), number)
			return got
		}

		maxInt := stored("max-int64", "9223372036854775807")
		past := stored("past-int64", "9223372036854775808")
		next := stored("past-int64-next", "9223372036854775809")
		huge := stored("huge", "123456789012345678901234567890")

		digest := func(app *v1beta1.Application) string {
			d, err := SpecDigest(&app.Spec)
			Expect(err).NotTo(HaveOccurred())
			return d
		}
		Expect(string(next.Spec.Components[0].Properties.Raw)).To(Equal(string(past.Spec.Components[0].Properties.Raw)),
			"the API server stores the two alike")
		Expect(digest(next)).To(Equal(digest(past)))
		Expect(digest(maxInt)).NotTo(Equal(digest(past)))
		Expect(digest(huge)).NotTo(Equal(digest(past)))
	})
})
