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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// signatureOfKey is the name of the key the Application's signature names.
func signatureOfKey(cli client.Client, name string) string {
	app := &v1beta1.Application{}
	Expect(cli.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: name}, app)).To(Succeed())
	keyID, _, _, _ := signedWith(&app.ObjectMeta)
	return keyID
}

var _ = Describe("The leader's pass over the Applications", func() {
	var (
		ctx    context.Context
		cli    client.Client
		lists  []string
		gets   []string
		now    time.Time
		counts []int
	)

	BeforeEach(func() {
		ctx, lists, gets, counts, now = context.Background(), nil, nil, nil, time.Now()
		cli = fake.NewClientBuilder().WithScheme(newScheme()).WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				switch list.(type) {
				case *metav1.PartialObjectMetadataList:
					lists = append(lists, "metadata")
				case *v1beta1.ApplicationList:
					lists = append(lists, "whole")
				}
				return c.List(ctx, list, opts...)
			},
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*v1beta1.Application); ok {
					gets = append(gets, key.Name)
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
	})

	// process is a vela-core process on the test's clock.
	process := func() *Keyring {
		keyring, err := New(cli, systemNamespace, true)
		Expect(err).NotTo(HaveOccurred())
		keyring.now = func() time.Time { return now }
		keyring.ReportUnverified = func(count int) { counts = append(counts, count) }
		Expect(keyring.Publish(ctx)).To(Succeed())
		return keyring
	}
	// stored creates the Application name of UID uid with meta's annotations.
	stored := func(name string, uid string, annotations map[string]string) *v1beta1.Application {
		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a", UID: k8stypes.UID("uid-" + uid), Annotations: annotations}}
		Expect(cli.Create(ctx, app)).To(Succeed())
		return app
	}
	identity := func() map[string]string {
		return map[string]string{oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: "kubevela:team-a"}
	}
	// signedAt signs annotations for the Application name of UID uid as keyring does, at a
	// create when atCreate.
	signedAt := func(keyring *Keyring, name, uid string, atCreate bool) map[string]string {
		meta := &metav1.ObjectMeta{Name: name, Namespace: "team-a", Annotations: identity()}
		if atCreate {
			keyring.Sign(meta, &v1beta1.ApplicationSpec{}, "")
		} else {
			keyring.Sign(meta, &v1beta1.ApplicationSpec{}, k8stypes.UID("uid-"+uid))
		}
		return meta.Annotations
	}

	It("lists metadata only, and reads in full only what it signs again", func() {
		leader := process()
		stored("bound", "1", signedAt(leader, "bound", "1", false))
		stored("created", "2", signedAt(leader, "created", "2", true))
		stored("unsigned", "3", identity())
		stored("anonymous", "4", nil)

		Expect(leader.Resign(ctx)).To(Succeed())
		Expect(lists).To(ConsistOf("metadata"))
		Expect(gets).To(ConsistOf("created"))
		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "created"}, got)).To(Succeed())
		_, c, _, _ := signedWith(&got.ObjectMeta)
		Expect(c.UID).To(Equal("uid-2"), "bound to its UID")
	})

	It("counts the Applications that record an identity without a signature that verifies and names them", func() {
		leader := process()
		stored("bound", "1", signedAt(leader, "bound", "1", false))
		stored("unsigned", "2", identity())
		stored("other-uid", "3", signedAt(leader, "other-uid", "30", false))
		forged := identity()
		forged[oam.AnnotationApplicationIdentitySignature] = forgedBy(leader.keyID)
		stored("forged", "4", forged)
		stored("anonymous", "5", nil)

		Expect(leader.Resign(ctx)).To(Succeed())
		Expect(counts).To(Equal([]int{3}))
	})

	It("checks the spec only of a signature not bound to the UID yet, and counts it at every pass while it does not match", func() {
		leader := process()
		bound := stored("bound", "1", signedAt(leader, "bound", "1", false))
		created := stored("created", "2", signedAt(leader, "created", "2", true))
		for _, app := range []*v1beta1.Application{bound, created} {
			app.Spec = v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "worker"}}}
			Expect(cli.Update(ctx, app)).To(Succeed(), "a spec changed past the webhook")
		}

		Expect(leader.Resign(ctx)).To(Succeed())
		Expect(leader.Resign(ctx)).To(Succeed())
		Expect(counts).To(Equal([]int{1, 1}), "only created, at both passes")
		Expect(Bound(bound)).To(HaveOccurred(), "the controller refuses bound when it reconciles it")
		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(created), got)).To(Succeed())
		_, c, _, _ := signedWith(&got.ObjectMeta)
		Expect(c.UID).To(BeEmpty(), "not bound to its UID")
	})

	Describe("when due", func() {
		var leader *Keyring
		passes := func() int {
			n := 0
			for _, l := range lists {
				if l == "metadata" {
					n++
				}
			}
			return n
		}

		BeforeEach(func() {
			leader = process()
			Expect(leader.ResignIfDue(ctx)).To(Succeed())
			Expect(passes()).To(Equal(1), "the first one is always due")
		})

		It("is skipped while nothing awaits signing again", func() {
			now = now.Add(BindInterval)
			Expect(leader.ResignIfDue(ctx)).To(Succeed())
			Expect(passes()).To(Equal(1))
		})

		It("runs once a replica says it signed at a create, and binds that Application's UID", func() {
			replica := process()
			stored("created", "1", signedAt(replica, "created", "1", true))
			Expect(leader.ResignIfDue(ctx)).To(Succeed())
			Expect(passes()).To(Equal(1), "the replica has not said so yet")

			Expect(replica.renewIfDue(ctx)).To(Succeed())
			Expect(leader.ResignIfDue(ctx)).To(Succeed())
			Expect(passes()).To(Equal(2))
			got := &v1beta1.Application{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "created"}, got)).To(Succeed())
			_, c, _, _ := signedWith(&got.ObjectMeta)
			Expect(c.UID).To(Equal("uid-1"))

			Expect(leader.ResignIfDue(ctx)).To(Succeed())
			Expect(passes()).To(Equal(2), "not again for the same create")
		})

		It("runs once a key an Application names has lost its process", func() {
			replica := process()
			stored("bound", "1", signedAt(replica, "bound", "1", false))
			Expect(leader.Resign(ctx)).To(Succeed())
			Expect(passes()).To(Equal(2), "a pass that finds the replica's key named")

			now = now.Add(HolderTimeout / 2)
			Expect(leader.Publish(ctx)).To(Succeed())
			Expect(leader.ResignIfDue(ctx)).To(Succeed())
			Expect(passes()).To(Equal(2), "the replica's key still has its process")

			now = now.Add(HolderTimeout/2 + time.Minute)
			Expect(leader.Publish(ctx)).To(Succeed())
			Expect(leader.ResignIfDue(ctx)).To(Succeed())
			Expect(passes()).To(Equal(3))
			Expect(signatureOfKey(cli, "bound")).To(Equal(leader.keyID), "signed again by the leader")
		})

		It("runs every SweepInterval to count", func() {
			now = now.Add(SweepInterval)
			Expect(leader.ResignIfDue(ctx)).To(Succeed())
			Expect(passes()).To(Equal(2))
		})
	})

	Describe("a replica", func() {
		It("says it signed at a create at its next tick, not only at its next renewal", func() {
			replica := process()
			Expect(replica.renewIfDue(ctx)).To(Succeed())
			published := func() time.Time {
				keyring, err := New(cli, systemNamespace, false)
				Expect(err).NotTo(HaveOccurred())
				Expect(keyring.reload(ctx)).To(Succeed())
				return keyring.creates[replica.keyID]
			}
			Expect(published()).To(BeZero())

			signedAt(replica, "created", "1", true)
			Expect(replica.renewIfDue(ctx)).To(Succeed())
			Expect(published()).NotTo(BeZero())
		})
	})
})
