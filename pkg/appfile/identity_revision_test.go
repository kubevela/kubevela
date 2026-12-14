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

package appfile

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// An Application pinned to a revision runs what the revision holds, as whoever the live
// Application says: the copy in the revision keeps the identity of the day it was made.
var _ = Describe("An Appfile generated from a revision for a live Application", func() {
	revision := func() *v1beta1.ApplicationRevision {
		return &v1beta1.ApplicationRevision{
			ObjectMeta: metav1.ObjectMeta{Name: "pinned-v1", Namespace: "default"},
			Spec: v1beta1.ApplicationRevisionSpec{ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
				Application: v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "pinned", Namespace: "default",
					Annotations: map[string]string{
						oam.AnnotationApplicationUsername:          "alice",
						oam.AnnotationApplicationGroup:             "kubevela:team-a",
						oam.AnnotationApplicationIdentitySignature: "0123456789abcdef.old",
						"note": "from the revision",
					}}},
			}},
		}
	}

	It("runs as the identity the live Application has now", func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
		live := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "pinned", Namespace: "default",
			Annotations: map[string]string{
				oam.AnnotationApplicationUsername:          "bob",
				oam.AnnotationApplicationIdentitySignature: "0123456789abcdef.new",
			}}}
		af, err := NewApplicationParser(nil).GenerateAppFileFromRevisionAs(context.Background(), revision(), live)
		Expect(err).NotTo(HaveOccurred())
		Expect(af.app.Annotations).To(Equal(map[string]string{
			oam.AnnotationApplicationUsername:          "bob",
			oam.AnnotationApplicationIdentitySignature: "0123456789abcdef.new",
			"note": "from the revision",
		}))
	})

	It("keeps the revision's own annotations while AuthenticateApplication is off", func() {
		live := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "pinned", Namespace: "default",
			Annotations: map[string]string{oam.AnnotationApplicationUsername: "bob"}}}
		af, err := NewApplicationParser(nil).GenerateAppFileFromRevisionAs(context.Background(), revision(), live)
		Expect(err).NotTo(HaveOccurred())
		Expect(af.app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "alice"))
	})

	It("keeps the revision's own annotations when read without a live Application", func() {
		af, err := NewApplicationParser(nil).GenerateAppFileFromRevision(context.Background(), revision())
		Expect(err).NotTo(HaveOccurred())
		Expect(af.app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "alice"))
	})
})
