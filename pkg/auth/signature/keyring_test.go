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
	"fmt"
	"slices"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const systemNamespace = "vela-system"

func newScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	Expect(v1beta1.AddToScheme(scheme)).To(Succeed())
	return scheme
}

// stamped is the metadata of an Application the webhook stamped for alice.
func stamped() *metav1.ObjectMeta {
	return &metav1.ObjectMeta{Name: "example", Namespace: "team-a", Annotations: map[string]string{
		oam.AnnotationApplicationUsername: "alice",
		oam.AnnotationApplicationGroup:    "kubevela:team-a",
	}}
}

// sign signs meta as the webhook does at the create of an Application with an empty spec.
func sign(k *Keyring, meta *metav1.ObjectMeta) { k.Sign(meta, &v1beta1.ApplicationSpec{}, "") }

// forgedBy is a signature annotation naming keyID, with well-formed claims and a signature
// nobody made.
func forgedBy(keyID string) string {
	encoded, _ := json.Marshal(claims{NamedBy: namedByName, SignedAt: time.Now().Unix()})
	return keyID + "." + base64.RawURLEncoding.EncodeToString(encoded) + ".AAAA"
}

var _ = Describe("The signature on an Application's identity", func() {
	var (
		ctx context.Context
		cli client.Client
	)

	// started is a vela-core process: a Keyring with a new key pair, its public key published.
	started := func() *Keyring {
		keyring, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring.Publish(ctx)).To(Succeed())
		return keyring
	}

	BeforeEach(func() {
		ctx = context.Background()
		cli = fake.NewClientBuilder().WithScheme(newScheme()).Build()
	})

	It("is accepted for the identity it was made for", func() {
		keyring := started()
		meta := stamped()
		sign(keyring, meta)
		Expect(meta.Annotations).To(HaveKey(oam.AnnotationApplicationIdentitySignature))
		Expect(keyring.Verify(ctx, meta)).To(BeTrue())
	})

	It("keeps the private key out of the cluster", func() {
		keyring := started()
		keys := &corev1.ConfigMap{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: KeysConfigMapName}, keys)).To(Succeed())
		Expect(keys.Data).To(HaveLen(1))
		for _, value := range keys.Data {
			Expect(value).NotTo(ContainSubstring(base64.StdEncoding.EncodeToString(keyring.private)))
			Expect(value).NotTo(ContainSubstring(base64.StdEncoding.EncodeToString(keyring.private.Seed())))
		}
	})

	DescribeTable("is refused once the identity or the Application it names is changed",
		func(change func(meta *metav1.ObjectMeta)) {
			keyring := started()
			meta := stamped()
			sign(keyring, meta)
			change(meta)
			Expect(keyring.Verify(ctx, meta)).To(BeFalse())
		},
		Entry("another username", func(meta *metav1.ObjectMeta) {
			meta.Annotations[oam.AnnotationApplicationUsername] = "bob"
		}),
		Entry("another group", func(meta *metav1.ObjectMeta) {
			meta.Annotations[oam.AnnotationApplicationGroup] = "kubevela:admins"
		}),
		Entry("a group added", func(meta *metav1.ObjectMeta) {
			meta.Annotations[oam.AnnotationApplicationGroup] = "kubevela:team-a,system:masters"
		}),
		Entry("a service account named", func(meta *metav1.ObjectMeta) {
			delete(meta.Annotations, oam.AnnotationApplicationUsername)
			meta.Annotations[oam.AnnotationApplicationServiceAccountName] = "deployer"
		}),
		Entry("the username removed", func(meta *metav1.ObjectMeta) {
			delete(meta.Annotations, oam.AnnotationApplicationUsername)
		}),
		Entry("copied to an Application of another name", func(meta *metav1.ObjectMeta) { meta.Name = "other" }),
		Entry("copied to another namespace", func(meta *metav1.ObjectMeta) { meta.Namespace = "team-b" }),
		Entry("the signature removed", func(meta *metav1.ObjectMeta) {
			delete(meta.Annotations, oam.AnnotationApplicationIdentitySignature)
		}),
		Entry("a signature that is not one", func(meta *metav1.ObjectMeta) {
			meta.Annotations[oam.AnnotationApplicationIdentitySignature] = "not-a-signature"
		}),
	)

	It("is refused when no identity was signed at all", func() {
		Expect(started().Verify(ctx, stamped())).To(BeFalse())
	})

	It("is refused when made with a key vela-core never published", func() {
		keyring := started()
		_, private, err := ed25519.GenerateKey(nil)
		Expect(err).NotTo(HaveOccurred())
		outsider := &Keyring{keyID: "0123456789abcdef", private: private, now: time.Now}
		meta := stamped()
		sign(outsider, meta)
		Expect(keyring.Verify(ctx, meta)).To(BeFalse())
	})

	It("is still accepted after vela-core restarts with a new key", func() {
		meta := stamped()
		sign(started(), meta)

		restarted := started()
		Expect(restarted.Verify(ctx, meta)).To(BeTrue(), "the old public key is still published")
		fresh := stamped()
		sign(restarted, fresh)
		Expect(fresh.Annotations[oam.AnnotationApplicationIdentitySignature]).
			NotTo(Equal(meta.Annotations[oam.AnnotationApplicationIdentitySignature]), "a new key signs after the restart")
	})

	It("is accepted by a replica that learns of the signer's key later", func() {
		verifier := started()
		signer := started() // publishes after verifier loaded the keys
		meta := stamped()
		sign(signer, meta)
		Expect(verifier.Verify(ctx, meta)).To(BeTrue())
	})

	It("is verified but not made by a process that does not sign", func() {
		signer := started()
		meta := stamped()
		sign(signer, meta)

		worker, err := New(cli, systemNamespace, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(worker.Publish(ctx)).To(Succeed())
		Expect(worker.Verify(ctx, meta)).To(BeTrue())

		unsigned := stamped()
		sign(worker, unsigned)
		Expect(unsigned.Annotations).NotTo(HaveKey(oam.AnnotationApplicationIdentitySignature))
		keys := &corev1.ConfigMap{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: KeysConfigMapName}, keys)).To(Succeed())
		Expect(keys.Data).To(HaveLen(1), "a process that does not sign publishes no key")
	})

	Describe("for an Application created from a generateName", func() {
		// admitted is the Application as the webhook sees it at the create: no name yet.
		admitted := func(keyring *Keyring) *metav1.ObjectMeta {
			meta := stamped()
			meta.Name, meta.GenerateName = "", "example-"
			sign(keyring, meta)
			return meta
		}

		It("is accepted once the API server has given it a name", func() {
			keyring := started()
			stored := admitted(keyring)
			stored.Name = "example-x7k2p"
			Expect(keyring.Verify(ctx, stored)).To(BeTrue())
		})

		It("is not accepted on an Application of another generateName, or of none", func() {
			keyring := started()
			other := admitted(keyring)
			other.Name, other.GenerateName = "other-x7k2p", "other-"
			Expect(keyring.Verify(ctx, other)).To(BeFalse())
			other.GenerateName = ""
			Expect(keyring.Verify(ctx, other)).To(BeFalse())
		})

		It("is made again by the leader for the name, and then holds whatever becomes of the generateName", func() {
			keyring := started()
			stored := admitted(keyring)
			stored.Name = "example-x7k2p"
			Expect(cli.Create(ctx, &v1beta1.Application{ObjectMeta: *stored})).To(Succeed())

			Expect(keyring.Resign(ctx)).To(Succeed())

			app := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "example-x7k2p"}, app)).To(Succeed())
			Expect(app.Annotations[oam.AnnotationApplicationIdentitySignature]).
				NotTo(Equal(stored.Annotations[oam.AnnotationApplicationIdentitySignature]))
			app.GenerateName = ""
			Expect(keyring.Verify(ctx, &app.ObjectMeta)).To(BeTrue())
		})
	})

	It("still accepts what this process signed while its key is missing from the ConfigMap", func() {
		keyring := started()
		meta := stamped()
		sign(keyring, meta)
		Expect(cli.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: systemNamespace, Name: KeysConfigMapName}})).To(Succeed())

		stranger := stamped()
		stranger.Annotations[oam.AnnotationApplicationIdentitySignature] = forgedBy("0123456789abcdef")
		Expect(keyring.Verify(ctx, stranger)).To(BeFalse()) // reads the ConfigMap again, and finds none
		Expect(keyring.Verify(ctx, meta)).To(BeTrue())

		Expect(keyring.Publish(ctx)).To(Succeed())
		keys := &corev1.ConfigMap{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: KeysConfigMapName}, keys)).To(Succeed())
		Expect(keys.Data).To(HaveKey(keyring.keyID), "the next renewal publishes the key again")
	})

	It("is looked for again after the keys could not be read", func() {
		signer := started()
		meta := stamped()
		sign(signer, meta)

		failing := true
		flaky := fake.NewClientBuilder().WithScheme(newScheme()).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, _ client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if failing {
					return errors.New("the API server is away")
				}
				return cli.Get(ctx, key, obj, opts...)
			},
		}).Build()
		verifier, err := New(flaky, systemNamespace, false)
		Expect(err).NotTo(HaveOccurred())

		Expect(verifier.Verify(ctx, meta)).To(BeFalse())
		failing = false
		Expect(verifier.Verify(ctx, meta)).To(BeTrue(), "the failed read is not remembered as an unknown key")
	})

	It("holds through restarts and several replicas signing, verifying and signing again at once", func() {
		const (
			generations = 4 // K1..K4: every replica restarts between generations
			replicas    = 3 // P1..P3
			perReplica  = 8 // Applications each replica signs in a generation
		)
		clock := time.Now()
		var mu sync.Mutex
		now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
		advance := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); clock = clock.Add(d) }
		start := func() *Keyring {
			keyring, err := New(cli, systemNamespace, true)
			Expect(err).NotTo(HaveOccurred())
			keyring.now = now
			Expect(keyring.Publish(ctx)).To(Succeed())
			return keyring
		}
		verifiedBy := func(keyring *Keyring, name string) bool {
			app := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: name}, app)).To(Succeed())
			return keyring.Verify(ctx, &app.ObjectMeta)
		}

		var honest, tampered []string
		for generation := 1; generation <= generations; generation++ {
			running := make([]*Keyring, replicas)
			for i := range running {
				running[i] = start()
			}

			// Every replica signs new Applications while the others verify and the leader signs again.
			var wg sync.WaitGroup
			for i, replica := range running {
				wg.Add(1)
				go func() {
					defer GinkgoRecover()
					defer wg.Done()
					for n := 0; n < perReplica; n++ {
						meta := stamped()
						meta.Name = fmt.Sprintf("app-k%d-p%d-%d", generation, i+1, n)
						sign(replica, meta)
						Expect(cli.Create(ctx, &v1beta1.Application{ObjectMeta: *meta})).To(Succeed())
						for _, other := range running {
							Expect(other.Verify(ctx, meta)).To(BeTrue(), "%s signed by replica %d", meta.Name, i+1)
						}
						Expect(replica.Publish(ctx)).To(Succeed())
					}
				}()
			}
			wg.Add(1)
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				for n := 0; n < 5; n++ {
					Expect(running[0].Resign(ctx)).To(Succeed())
				}
			}()
			wg.Wait()
			for i := range running {
				for n := 0; n < perReplica; n++ {
					honest = append(honest, fmt.Sprintf("app-k%d-p%d-%d", generation, i+1, n))
				}
			}

			// One Application of this generation has its identity changed where no webhook sees it.
			victim := &v1beta1.Application{}
			name := fmt.Sprintf("app-k%d-p1-0", generation)
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: name}, victim)).To(Succeed())
			victim.Annotations[oam.AnnotationApplicationGroup] = "kubevela:admins"
			Expect(cli.Update(ctx, victim)).To(Succeed())
			tampered = append(tampered, name)

			// The replicas of this generation go away: nobody renews their keys any more. The
			// next generation's leader signs again what they signed, then forgets their keys.
			advance(2 * KeyRetention)
			leader := start()
			Expect(leader.Resign(ctx)).To(Succeed())

			keys := &corev1.ConfigMap{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: KeysConfigMapName}, keys)).To(Succeed())
			Expect(len(keys.Data)).To(BeNumerically("<=", 1+generation), "old keys do not pile up: the leader's, and one per tampered Application")
			for _, name := range honest {
				if !slices.Contains(tampered, name) {
					Expect(verifiedBy(leader, name)).To(BeTrue(), "%s after generation %d", name, generation)
				}
			}
			for _, name := range tampered {
				Expect(verifiedBy(leader, name)).To(BeFalse(), "%s was tampered with and never verifies again", name)
			}
		}
		Expect(honest).To(HaveLen(generations * replicas * perReplica))
	})

	Describe("after a restart", func() {
		application := func(name string, meta *metav1.ObjectMeta) *v1beta1.Application {
			app := &v1beta1.Application{ObjectMeta: *meta.DeepCopy()}
			app.Name = name
			return app
		}
		signatureOf := func(name string) string {
			app := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: name}, app)).To(Succeed())
			return app.Annotations[oam.AnnotationApplicationIdentitySignature]
		}
		publishedKeys := func() map[string]string {
			keys := &corev1.ConfigMap{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: KeysConfigMapName}, keys)).To(Succeed())
			return keys.Data
		}
		// later is a process started after the keys published so far went without renewal for d.
		later := func(d time.Duration) *Keyring {
			at := time.Now().Add(d)
			keyring, err := New(cli, systemNamespace, true)
			Expect(err).NotTo(HaveOccurred())
			keyring.now = func() time.Time { return at }
			Expect(keyring.Publish(ctx)).To(Succeed())
			return keyring
		}

		It("signs again, with the new key, what a key without a process signed, and nothing else", func() {
			old := started()
			signed := stamped()
			signed.Name = "signed"
			sign(old, signed)
			forged := stamped()
			forged.Name = "forged"
			forged.Annotations[oam.AnnotationApplicationIdentitySignature] = forgedBy(old.keyID)
			Expect(cli.Create(ctx, application("signed", signed))).To(Succeed())
			Expect(cli.Create(ctx, application("unsigned", stamped()))).To(Succeed())
			Expect(cli.Create(ctx, application("forged", forged))).To(Succeed())

			restarted := later(2 * HolderTimeout)
			Expect(restarted.Resign(ctx)).To(Succeed())

			resigned := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "signed"}, resigned)).To(Succeed())
			Expect(resigned.Annotations[oam.AnnotationApplicationIdentitySignature]).To(HavePrefix(restarted.keyID + "."))
			Expect(restarted.Verify(ctx, &resigned.ObjectMeta)).To(BeTrue())
			Expect(signatureOf("unsigned")).To(BeEmpty(), "an identity nobody signed is not vouched for")
			Expect(signatureOf("forged")).To(Equal(forged.Annotations[oam.AnnotationApplicationIdentitySignature]), "nor is one with a signature that does not verify")
		})

		It("leaves to a replica that still holds its key what that replica signed for the Application's UID", func() {
			replica := started()
			meta := stamped()
			meta.UID = "uid-1"
			replica.Sign(meta, &v1beta1.ApplicationSpec{}, meta.UID)
			Expect(cli.Create(ctx, application("example", meta))).To(Succeed())

			leader := started()
			Expect(leader.Resign(ctx)).To(Succeed())
			Expect(signatureOf("example")).To(HavePrefix(replica.keyID + "."))
		})

		It("binds to the UID what a replica that still holds its key signed at a create", func() {
			replica := started()
			meta := stamped()
			sign(replica, meta)
			app := application("example", meta)
			app.UID = "uid-1"
			Expect(cli.Create(ctx, app)).To(Succeed())

			leader := started()
			Expect(leader.Resign(ctx)).To(Succeed())
			got := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "example"}, got)).To(Succeed())
			_, c, _, ok := signedWith(&got.ObjectMeta)
			Expect(ok).To(BeTrue())
			Expect(c.UID).To(Equal("uid-1"))
			Expect(leader.VerifyApplication(ctx, got)).To(BeTrue())
		})

		It("forgets a key no process holds once nothing is signed with it", func() {
			old := started()
			meta := stamped()
			sign(old, meta)
			Expect(cli.Create(ctx, application("example", meta))).To(Succeed())

			restarted := later(2 * KeyRetention)
			Expect(publishedKeys()).To(HaveKey(old.keyID))

			Expect(restarted.Resign(ctx)).To(Succeed())
			Expect(signatureOf("example")).To(HavePrefix(restarted.keyID + "."))
			Expect(publishedKeys()).To(HaveKey(restarted.keyID))
			Expect(publishedKeys()).NotTo(HaveKey(old.keyID))
		})

		It("keeps a key renewed a moment ago, and one an Application still names", func() {
			idle := started()
			gone := started()
			meta := stamped()
			sign(gone, meta)
			meta.Annotations[oam.AnnotationApplicationGroup] = "kubevela:admins" // no longer verifies, so is not signed again
			Expect(cli.Create(ctx, application("example", meta))).To(Succeed())

			leader := started()
			Expect(leader.Resign(ctx)).To(Succeed())
			Expect(publishedKeys()).To(HaveKey(idle.keyID), "renewed a moment ago")

			leader = later(2 * KeyRetention)
			Expect(leader.Resign(ctx)).To(Succeed())
			Expect(publishedKeys()).NotTo(HaveKey(idle.keyID), "not renewed for longer than the retention")
			Expect(publishedKeys()).To(HaveKey(gone.keyID), "an Application still names it")
		})
	})
})
