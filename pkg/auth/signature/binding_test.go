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
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// webservice is a spec with one component of the given image.
func webservice(image string) v1beta1.ApplicationSpec {
	return v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
		Name: "web", Type: "webservice",
		Properties: &runtime.RawExtension{Raw: []byte(`{"image":"` + image + `","ports":[{"port":80}]}`)},
	}}}
}

var _ = Describe("The signature bound to the Application it was made for", func() {
	var (
		ctx     context.Context
		cli     client.Client
		keyring *Keyring
	)
	created := metav1.NewTime(time.Now().Truncate(time.Second))

	BeforeEach(func() {
		ctx = context.Background()
		cli = fake.NewClientBuilder().WithScheme(newScheme()).Build()
		var err error
		keyring, err = New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring.Publish(ctx)).To(Succeed())
	})

	// admitted is alice's Application as the webhook signs it at the create: no UID, no
	// creation time.
	admitted := func(spec v1beta1.ApplicationSpec) *v1beta1.Application {
		app := &v1beta1.Application{ObjectMeta: *stamped(), Spec: spec}
		keyring.Sign(&app.ObjectMeta, &app.Spec, "")
		return app
	}
	// stored is app as the API server stores it: with a UID and a creation time.
	stored := func(app *v1beta1.Application, uid types.UID, at metav1.Time) *v1beta1.Application {
		app = app.DeepCopy()
		app.UID, app.CreationTimestamp = uid, at
		return app
	}
	// updated is app after an update that passed the webhook: signed for its UID and spec.
	updated := func(app *v1beta1.Application) *v1beta1.Application {
		app = app.DeepCopy()
		keyring.Sign(&app.ObjectMeta, &app.Spec, app.UID)
		return app
	}
	pasted := func(from, to *v1beta1.Application) {
		for _, key := range []string{oam.AnnotationApplicationUsername, oam.AnnotationApplicationGroup, oam.AnnotationApplicationIdentitySignature} {
			metav1.SetMetaDataAnnotation(&to.ObjectMeta, key, from.Annotations[key])
		}
	}

	It("verifies on the Application it was made for, at the create and after an update", func() {
		app := stored(admitted(webservice("nginx")), "uid-1", created)
		Expect(keyring.VerifyApplication(ctx, app)).To(BeTrue())
		Expect(keyring.VerifyApplication(ctx, updated(app))).To(BeTrue())
	})

	It("does not verify once copied to an Application of another name", func() {
		app := updated(stored(admitted(webservice("nginx")), "uid-1", created))
		other := app.DeepCopy()
		other.Name, other.UID = "other", "uid-2"
		Expect(keyring.Verify(ctx, &other.ObjectMeta)).To(BeFalse())
		Expect(keyring.VerifyApplication(ctx, other)).To(BeFalse())
	})

	Describe("pasted on an Application created again with the same name and spec", func() {
		It("does not verify when it names the UID of the deleted one", func() {
			deleted := updated(stored(admitted(webservice("nginx")), "uid-1", created))
			again := stored(&v1beta1.Application{ObjectMeta: *stamped(), Spec: webservice("nginx")}, "uid-2", metav1.NewTime(created.Add(time.Hour)))
			pasted(deleted, again)
			Expect(keyring.Verify(ctx, &again.ObjectMeta)).To(BeTrue(), "the signature itself is intact")
			Expect(Bound(again)).To(MatchError(ContainSubstring("another Application of this name")))
			Expect(keyring.VerifyApplication(ctx, again)).To(BeFalse())
		})

		It("does not verify when made at the create of the deleted one, longer ago than the skew", func() {
			deleted := stored(admitted(webservice("nginx")), "uid-1", created)
			again := stored(&v1beta1.Application{ObjectMeta: *stamped(), Spec: webservice("nginx")}, "uid-2",
				metav1.NewTime(created.Add(CreationSkew+time.Minute)))
			pasted(deleted, again)
			Expect(keyring.VerifyApplication(ctx, again)).To(BeFalse())
		})

		It("still verifies when created again within the skew of the first create (the window left open)", func() {
			deleted := stored(admitted(webservice("nginx")), "uid-1", created)
			again := stored(&v1beta1.Application{ObjectMeta: *stamped(), Spec: webservice("nginx")}, "uid-2",
				metav1.NewTime(created.Add(CreationSkew/2)))
			pasted(deleted, again)
			Expect(keyring.VerifyApplication(ctx, again)).To(BeTrue())
		})
	})

	It("does not verify once the spec is changed with the signature kept", func() {
		app := updated(stored(admitted(webservice("nginx")), "uid-1", created))
		app.Spec = webservice("attacker/miner")
		Expect(keyring.Verify(ctx, &app.ObjectMeta)).To(BeTrue(), "the metadata alone is as signed")
		Expect(Bound(app)).To(MatchError(ContainSubstring("spec changed")))
		Expect(keyring.VerifyApplication(ctx, app)).To(BeFalse())
	})

	It("verifies again after an honest edit through the webhook", func() {
		app := updated(stored(admitted(webservice("nginx")), "uid-1", created))
		app.Spec = webservice("nginx:1.27")
		Expect(keyring.VerifyApplication(ctx, updated(app))).To(BeTrue())
	})

	It("still verifies after an edit of the labels, annotations or finalizers only", func() {
		app := updated(stored(admitted(webservice("nginx")), "uid-1", created))
		app.Labels = map[string]string{"team": "a"}
		app.Annotations["app.oam.dev/publishVersion"] = "v2"
		app.Finalizers = []string{"app.oam.dev/resource-tracker-finalizer"}
		Expect(keyring.VerifyApplication(ctx, app)).To(BeTrue())
	})

	It("is bound to the UID by the leader for an Application created from a generateName", func() {
		app := &v1beta1.Application{ObjectMeta: *stamped(), Spec: webservice("nginx")}
		app.Name, app.GenerateName = "", "example-"
		keyring.Sign(&app.ObjectMeta, &app.Spec, "")
		app.Name, app.UID = "example-x7k2p", "uid-1"
		Expect(cli.Create(ctx, app)).To(Succeed())
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(app), app)).To(Succeed())
		Expect(keyring.VerifyApplication(ctx, app)).To(BeTrue(), "the provisional signature holds until the leader signs again")

		Expect(keyring.Resign(ctx)).To(Succeed())
		resigned := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(app), resigned)).To(Succeed())
		_, c, _, ok := signedWith(&resigned.ObjectMeta)
		Expect(ok).To(BeTrue())
		Expect(c.NamedBy).To(Equal(namedByName))
		Expect(c.UID).To(Equal(string(resigned.UID)))
		Expect(keyring.VerifyApplication(ctx, resigned)).To(BeTrue())

		again := resigned.DeepCopy()
		again.UID = "uid-of-another"
		Expect(keyring.VerifyApplication(ctx, again)).To(BeFalse())
	})

	It("is not signed again by the leader once the spec no longer matches it", func() {
		old, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(old.Publish(ctx)).To(Succeed())
		app := &v1beta1.Application{ObjectMeta: *stamped(), Spec: webservice("nginx")}
		old.Sign(&app.ObjectMeta, &app.Spec, "")
		app.Spec = webservice("attacker/miner")
		Expect(cli.Create(ctx, app)).To(Succeed())
		signedBefore := app.Annotations[oam.AnnotationApplicationIdentitySignature]

		at := time.Now().Add(2 * HolderTimeout)
		leader, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		leader.now = func() time.Time { return at }
		Expect(leader.Publish(ctx)).To(Succeed())
		Expect(leader.Resign(ctx)).To(Succeed())

		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(app), got)).To(Succeed())
		Expect(got.Annotations[oam.AnnotationApplicationIdentitySignature]).To(Equal(signedBefore))
		Expect(leader.VerifyApplication(ctx, got)).To(BeFalse())
	})

	It("refuses a signature over the previous payload, and the leader leaves it as it is", func() {
		app := &v1beta1.Application{ObjectMeta: *stamped(), Spec: webservice("nginx")}
		v1, _ := json.Marshal([]string{"kubevela-identity-v1", app.Namespace, "name", app.Name, "alice", "kubevela:team-a", ""})
		old := keyring.keyID + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(keyring.private, v1))
		app.Annotations[oam.AnnotationApplicationIdentitySignature] = old
		Expect(keyring.VerifyApplication(ctx, app)).To(BeFalse())
		Expect(cli.Create(ctx, app)).To(Succeed())

		at := time.Now().Add(2 * HolderTimeout)
		leader, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		leader.now = func() time.Time { return at }
		Expect(leader.Publish(ctx)).To(Succeed())
		Expect(leader.Resign(ctx)).To(Succeed())
		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(app), got)).To(Succeed())
		Expect(got.Annotations[oam.AnnotationApplicationIdentitySignature]).To(Equal(old))
	})

	Describe("with the version of the digest it names", func() {
		// withDigestVersion signs app as a release whose digest rules are version, digested by
		// digest, would. It leaves digesters alone: a spec registers the version it verifies with.
		withDigestVersion := func(app *v1beta1.Application, version string, digest func(*v1beta1.ApplicationSpec) (string, error)) {
			c := claims{NamedBy: namedByName, UID: string(app.UID), SignedAt: time.Now().Unix(), Digest: version}
			var err error
			c.Spec, err = digest(&app.Spec)
			Expect(err).NotTo(HaveOccurred())
			encoded, _ := json.Marshal(c)
			metav1.SetMetaDataAnnotation(&app.ObjectMeta, oam.AnnotationApplicationIdentitySignature, keyring.keyID+"."+
				base64.RawURLEncoding.EncodeToString(encoded)+"."+base64.RawURLEncoding.EncodeToString(ed25519.Sign(keyring.private, payload(&app.ObjectMeta, c))))
		}

		It("is signed with the current version", func() {
			app := updated(stored(admitted(webservice("nginx")), "uid-1", created))
			_, c, _, ok := signedWith(&app.ObjectMeta)
			Expect(ok).To(BeTrue())
			Expect(c.Digest).To(Equal(digestVersion))
		})

		It("is checked by the rules of an older version this release still knows", func() {
			older := func(spec *v1beta1.ApplicationSpec) (string, error) {
				return "older-rules:" + spec.Components[0].Type, nil
			}
			app := stored(&v1beta1.Application{ObjectMeta: *stamped(), Spec: webservice("nginx")}, "uid-1", created)
			withDigestVersion(app, "0", older)
			digesters["0"] = older
			DeferCleanup(func() { delete(digesters, "0") })
			Expect(keyring.VerifyApplication(ctx, app)).To(BeTrue())
			app.Spec.Components[0].Type = "worker"
			Expect(keyring.VerifyApplication(ctx, app)).To(BeFalse())
		})

		It("does not verify with a version this release does not know, and is not destroyed", func() {
			app := stored(&v1beta1.Application{ObjectMeta: *stamped(), Spec: webservice("nginx")}, "uid-1", created)
			withDigestVersion(app, "99", SpecDigest)
			Expect(keyring.Verify(ctx, &app.ObjectMeta)).To(BeTrue(), "the signature itself is intact")
			Expect(Bound(app)).To(MatchError(ContainSubstring(`spec digest version "99"`)))
			Expect(keyring.VerifyApplication(ctx, app)).To(BeFalse())
			signedBefore := app.Annotations[oam.AnnotationApplicationIdentitySignature]
			Expect(cli.Create(ctx, app)).To(Succeed())

			at := time.Now().Add(2 * HolderTimeout)
			leader, err := New(cli, systemNamespace, true)
			Expect(err).NotTo(HaveOccurred())
			leader.now = func() time.Time { return at }
			Expect(leader.Publish(ctx)).To(Succeed())
			Expect(leader.Resign(ctx)).To(Succeed())
			got := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(app), got)).To(Succeed())
			Expect(got.Annotations[oam.AnnotationApplicationIdentitySignature]).To(Equal(signedBefore))

			digesters["99"] = SpecDigest
			DeferCleanup(func() { delete(digesters, "99") })
			Expect(keyring.VerifyApplication(ctx, got)).To(BeTrue(), "a release that knows the version verifies it")
		})
	})
})

var _ = Describe("The digest of an Application spec", func() {
	digest := func(spec v1beta1.ApplicationSpec) string {
		d, err := SpecDigest(&spec)
		Expect(err).NotTo(HaveOccurred())
		return d
	}
	withProperties := func(raw string) v1beta1.ApplicationSpec {
		return v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
			Name: "web", Type: "webservice", Properties: &runtime.RawExtension{Raw: []byte(raw)}}}}
	}

	DescribeTable("is the same for what the controller cannot tell apart",
		func(a, b v1beta1.ApplicationSpec) { Expect(digest(a)).To(Equal(digest(b))) },
		Entry("properties in another key order",
			withProperties(`{"image":"nginx","env":[{"name":"A","value":"1"}],"cpu":"1"}`),
			withProperties(`{"cpu":"1","env":[{"value":"1","name":"A"}],"image":"nginx"}`)),
		Entry("numbers spelled otherwise", withProperties(`{"replicas":1e1,"ratio":0.50}`), withProperties(`{"replicas":10,"ratio":0.5}`)),
		Entry("white space", withProperties("{ \"image\" :\n \"nginx\" }"), withProperties(`{"image":"nginx"}`)),
		Entry("an empty list for an absent one",
			v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{}, Policies: []v1beta1.AppPolicy{}},
			v1beta1.ApplicationSpec{}),
		Entry("null properties for absent ones",
			v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice", Properties: &runtime.RawExtension{}}}},
			v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}}),
		Entry("an in-memory replica key",
			v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice", ReplicaKey: "beijing"}}},
			v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}}),
	)

	DescribeTable("differs for what the controller runs differently",
		func(a, b v1beta1.ApplicationSpec) { Expect(digest(a)).NotTo(Equal(digest(b))) },
		Entry("another image", withProperties(`{"image":"nginx"}`), withProperties(`{"image":"miner"}`)),
		Entry("a false property for an absent one", withProperties(`{"enabled":false}`), withProperties(`{}`)),
		Entry("an empty list property for an absent one", withProperties(`{"ports":[]}`), withProperties(`{}`)),
		Entry("a null property for an absent one", withProperties(`{"a":null}`), withProperties(`{}`)),
		Entry("components in another order",
			v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "a", Type: "t"}, {Name: "b", Type: "t"}}},
			v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "b", Type: "t"}, {Name: "a", Type: "t"}}}),
		Entry("a workflow that is empty for none",
			v1beta1.ApplicationSpec{Workflow: &v1beta1.Workflow{}}, v1beta1.ApplicationSpec{}),
		Entry("a policy added",
			v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{Name: "topo", Type: "topology"}}}, v1beta1.ApplicationSpec{}),
	)
})
