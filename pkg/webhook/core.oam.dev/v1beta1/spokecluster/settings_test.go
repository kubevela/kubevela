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

package spokecluster

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

var _ = Describe("ValidateSettingAnnotations", func() {
	DescribeTable("accepts",
		func(key, value string) {
			gomega.Expect(ValidateSettingAnnotations(map[string]string{key: value})).To(gomega.BeEmpty())
		},
		Entry("token refresh interval of 1m", credential.AnnotationTokenRefreshInterval, "1m"),
		Entry("token refresh interval of 5m", credential.AnnotationTokenRefreshInterval, "5m"),
		Entry("describe interval of 1h30m", credential.AnnotationDescribeInterval, "1h30m"),
		Entry("describe interval of 60s", credential.AnnotationDescribeInterval, "60s"),
		Entry("CA retention of 0", credential.AnnotationCARetention, "0"),
		Entry("CA retention of 0s", credential.AnnotationCARetention, "0s"),
		Entry("CA retention of 168h", credential.AnnotationCARetention, "168h"),
		Entry("an annotation that is not a setting", "example.com/other", "not a duration"),
	)

	DescribeTable("refuses, naming the annotation",
		func(key, value, want string) {
			errs := ValidateSettingAnnotations(map[string]string{key: value})
			gomega.Expect(errs).To(gomega.HaveLen(1))
			gomega.Expect(errs[0].Field).To(gomega.Equal("metadata.annotations[" + key + "]"))
			gomega.Expect(errs[0].Error()).To(gomega.ContainSubstring("annotation " + key + " " + want))
		},
		Entry("token refresh interval that is not a duration", credential.AnnotationTokenRefreshInterval, "5 minutes", "must be a Go duration"),
		Entry("token refresh interval with no unit", credential.AnnotationTokenRefreshInterval, "300", "must be a Go duration"),
		Entry("token refresh interval below 1m", credential.AnnotationTokenRefreshInterval, "59s", "must be at least 1m0s"),
		Entry("describe interval below 1m", credential.AnnotationDescribeInterval, "30s", "must be at least 1m0s"),
		Entry("describe interval of 0", credential.AnnotationDescribeInterval, "0", "must be at least 1m0s"),
		Entry("describe interval that is empty", credential.AnnotationDescribeInterval, "", "must be a Go duration"),
		Entry("negative CA retention", credential.AnnotationCARetention, "-1h", "must be 0 or more"),
		Entry("CA retention that is not a duration", credential.AnnotationCARetention, "a week", "must be a Go duration"),
	)

	It("reports every bad setting", func() {
		errs := ValidateSettingAnnotations(map[string]string{
			credential.AnnotationTokenRefreshInterval: "10s",
			credential.AnnotationDescribeInterval:     "x",
			credential.AnnotationCARetention:          "-1s",
		})
		gomega.Expect(errs).To(gomega.HaveLen(3))
	})

	It("is part of Validate", func() {
		sc := validProviderSpoke()
		sc.Annotations = map[string]string{credential.AnnotationDescribeInterval: "10s"}
		gomega.Expect(Validate(sc)).To(gomega.HaveLen(1))
	})
})

var _ = Describe("ValidatingHandler setting annotations", func() {
	var handler *ValidatingHandler

	BeforeEach(func() {
		handler = &ValidatingHandler{Decoder: decoder, Client: fake.NewClientBuilder().WithScheme(testScheme).Build()}
	})

	handleUpdate := func(old, next *v1beta1.SpokeCluster) bool {
		req := newSpokeClusterRequest(next, admissionv1.Update)
		raw, err := json.Marshal(old)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		req.OldObject = runtime.RawExtension{Raw: raw}
		return handler.Handle(context.Background(), req).Allowed
	}

	It("denies a create with a bad setting", func() {
		sc := validProviderSpoke()
		sc.Annotations = map[string]string{credential.AnnotationTokenRefreshInterval: "30s"}
		resp := handler.Handle(context.Background(), newSpokeClusterRequest(sc, admissionv1.Create))
		gomega.Expect(resp.Allowed).To(gomega.BeFalse())
		gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring(credential.AnnotationTokenRefreshInterval))
	})

	It("checks an update that changes only a setting", func() {
		old := validProviderSpoke()
		next := old.DeepCopy()
		next.Annotations = map[string]string{credential.AnnotationDescribeInterval: "10m"}
		gomega.Expect(handleUpdate(old, next)).To(gomega.BeTrue())

		next.Annotations[credential.AnnotationDescribeInterval] = "10"
		gomega.Expect(handleUpdate(old, next)).To(gomega.BeFalse())
	})

	It("lets a setting be tuned on a stored object that fails other checks", func() {
		old := validProviderSpoke()
		old.Spec.Mode = v1beta1.SpokeClusterModeProvision
		next := old.DeepCopy()
		next.Annotations = map[string]string{credential.AnnotationCARetention: "0"}
		gomega.Expect(handleUpdate(old, next)).To(gomega.BeTrue())
	})

	It("still admits an update that leaves spec and settings alone", func() {
		old := validProviderSpoke()
		old.Annotations = map[string]string{credential.AnnotationDescribeInterval: "10s"}
		next := old.DeepCopy()
		next.Finalizers = []string{"spokecluster.core.oam.dev/finalizer"}
		gomega.Expect(handleUpdate(old, next)).To(gomega.BeTrue(),
			"a value stored before the check existed must not block the finalizer")
	})
})
