/*
 /*
Copyright 2022 The KubeVela Authors.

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
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var _ = Describe("Test Application Mutator", func() {

	var mutatingHandler *MutatingHandler

	BeforeEach(func() {
		mutatingHandler = &MutatingHandler{
			skipUsers: []string{types.VelaCoreName},
			Decoder:   decoder,
		}
	})

	It("Test Application Mutator [no authentication]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=false", features.AuthenticateApplication))).Should(Succeed())
		resp := mutatingHandler.Handle(ctx, admission.Request{
			AdmissionRequest: admissionv1.AdmissionRequest{
				Object: runtime.RawExtension{Raw: []byte(`{}`)},
			},
		})
		Expect(resp.Allowed).Should(BeTrue())
		Expect(resp.Patches).Should(BeNil())
	})

	It("Test Application Mutator [ignore authentication]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", features.AuthenticateApplication))).Should(Succeed())
		resp := mutatingHandler.Handle(ctx, admission.Request{
			AdmissionRequest: admissionv1.AdmissionRequest{
				UserInfo: authv1.UserInfo{Username: types.VelaCoreName},
				Object:   runtime.RawExtension{Raw: []byte(`{}`)},
			}})
		Expect(resp.Allowed).Should(BeTrue())
		Expect(resp.Patches).Should(BeNil())
	})

	It("Test Application Mutator [bad request]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", features.AuthenticateApplication))).Should(Succeed())
		req := admission.Request{
			AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Create,
				Resource:  metav1.GroupVersionResource{Group: v1beta1.Group, Version: v1beta1.Version, Resource: "applications"},
				Object:    runtime.RawExtension{Raw: []byte("bad request")},
			},
		}
		resp := mutatingHandler.Handle(ctx, req)
		Expect(resp.Allowed).Should(BeFalse())
	})

	It("Test Application Mutator [bad request with service-account]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", features.AuthenticateApplication))).Should(Succeed())
		req := admission.Request{
			AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Create,
				Resource:  metav1.GroupVersionResource{Group: v1beta1.Group, Version: v1beta1.Version, Resource: "applications"},
				Object:    runtime.RawExtension{Raw: []byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"Application","metadata":{"name":"example","annotations":{"app.oam.dev/service-account-name":"default"}}}`)},
			},
		}
		resp := mutatingHandler.Handle(ctx, req)
		Expect(resp.Allowed).Should(BeFalse())
		Expect(resp.Result.Message).Should(ContainSubstring("service-account annotation is not permitted when authentication enabled"))
	})

	It("Test Application Mutator [strip identity annotations when authentication disabled]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=false", features.AuthenticateApplication))).Should(Succeed())
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "escalate",
				Namespace: "tenant-a",
				Annotations: map[string]string{
					oam.AnnotationApplicationUsername:           "system:masters",
					oam.AnnotationApplicationGroup:              "system:masters",
					oam.AnnotationApplicationServiceAccountName: "privileged-sa",
					"app.oam.dev/keep-me":                       "value",
				},
			},
		}
		modified, err := mutatingHandler.handleIdentity(ctx, admission.Request{}, nil, app)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(modified).Should(BeTrue())
		Expect(app.Annotations).ShouldNot(HaveKey(oam.AnnotationApplicationUsername))
		Expect(app.Annotations).ShouldNot(HaveKey(oam.AnnotationApplicationGroup))
		Expect(app.Annotations).ShouldNot(HaveKey(oam.AnnotationApplicationServiceAccountName))
		Expect(app.Annotations).Should(HaveKeyWithValue("app.oam.dev/keep-me", "value"))
	})

	It("Test Application Mutator [no-op when authentication disabled and no identity annotations]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=false", features.AuthenticateApplication))).Should(Succeed())
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "clean",
				Namespace:   "tenant-a",
				Annotations: map[string]string{"app.oam.dev/keep-me": "value"},
			},
		}
		modified, err := mutatingHandler.handleIdentity(ctx, admission.Request{}, nil, app)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(modified).Should(BeFalse())
		Expect(app.Annotations).Should(HaveKeyWithValue("app.oam.dev/keep-me", "value"))
	})

	It("Test Application Mutator [no-op when authentication disabled and annotations nil]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=false", features.AuthenticateApplication))).Should(Succeed())
		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "nil-annotations"}}
		modified, err := mutatingHandler.handleIdentity(ctx, admission.Request{}, nil, app)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(modified).Should(BeFalse())
	})

	It("Test Application Mutator [strip identity annotations end-to-end via patch]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=false", features.AuthenticateApplication))).Should(Succeed())
		req := admission.Request{
			AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Create,
				Resource:  metav1.GroupVersionResource{Group: v1beta1.Group, Version: v1beta1.Version, Resource: "applications"},
				Object:    runtime.RawExtension{Raw: []byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"Application","metadata":{"name":"escalate","namespace":"tenant-a","annotations":{"app.oam.dev/username":"system:masters","app.oam.dev/group":"system:masters","app.oam.dev/keep-me":"value"}}}`)},
			},
		}
		resp := mutatingHandler.Handle(ctx, req)
		Expect(resp.Allowed).Should(BeTrue())
		Expect(resp.Patches).Should(ContainElement(jsonpatch.JsonPatchOperation{
			Operation: "remove",
			Path:      "/metadata/annotations/app.oam.dev~1username",
		}))
		Expect(resp.Patches).Should(ContainElement(jsonpatch.JsonPatchOperation{
			Operation: "remove",
			Path:      "/metadata/annotations/app.oam.dev~1group",
		}))
		Expect(resp.Patches).ShouldNot(ContainElement(jsonpatch.JsonPatchOperation{
			Operation: "remove",
			Path:      "/metadata/annotations/app.oam.dev~1keep-me",
		}))
	})

	It("Test Application Mutator [strip identity annotations on update]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=false", features.AuthenticateApplication))).Should(Succeed())
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "escalate",
				Namespace: "tenant-a",
				Annotations: map[string]string{
					oam.AnnotationApplicationUsername: "system:masters",
					oam.AnnotationApplicationGroup:    "system:masters",
				},
			},
		}
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Update}}
		modified, err := mutatingHandler.handleIdentity(ctx, req, app.DeepCopy(), app)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(modified).Should(BeTrue())
		Expect(app.Annotations).ShouldNot(HaveKey(oam.AnnotationApplicationUsername))
		Expect(app.Annotations).ShouldNot(HaveKey(oam.AnnotationApplicationGroup))
	})

	It("Test Application Mutator [with patch]", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", features.AuthenticateApplication))).Should(Succeed())
		req := admission.Request{
			AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Create,
				Resource:  metav1.GroupVersionResource{Group: v1beta1.Group, Version: v1beta1.Version, Resource: "applications"},
				Object:    runtime.RawExtension{Raw: []byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"Application","metadata":{"name":"example"},"spec":{"workflow":{"steps":[{"properties":{"duration":"3s"},"type":"suspend"}]}}}`)},
				UserInfo: authv1.UserInfo{
					Username: "example-user",
					Groups:   []string{"kubevela:example-group1", "kubevela:example-group2"},
				},
			},
		}
		resp := mutatingHandler.Handle(ctx, req)
		Expect(resp.Allowed).Should(BeTrue())
		Expect(resp.Patches).Should(ContainElement(jsonpatch.JsonPatchOperation{
			Operation: "add",
			Path:      "/metadata/annotations",
			Value: map[string]interface{}{
				oam.AnnotationApplicationGroup: "kubevela:example-group1,kubevela:example-group2",
			},
		}))
		Expect(resp.Patches).Should(ContainElement(jsonpatch.JsonPatchOperation{
			Operation: "add",
			Path:      "/spec/workflow/steps/0/name",
			Value:     "step-0",
		}))
	})
})

var _ = Describe("The identity an Application runs as", func() {
	const (
		creator          = "alice"
		creatorGroups    = "kubevela:team-a"
		garbageCollector = "system:serviceaccount:kube-system:generic-garbage-collector"
	)

	var handler *MutatingHandler

	BeforeEach(func() {
		handler = &MutatingHandler{skipUsers: []string{types.VelaCoreName}, Decoder: decoder}
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", features.AuthenticateApplication))).To(Succeed())
		withUser := auth.AuthenticationWithUser
		auth.AuthenticationWithUser = true
		DeferCleanup(func() { auth.AuthenticationWithUser = withUser })
	})

	// stamped is an Application alice wrote: one component, her identity stamped.
	stamped := func() *v1beta1.Application {
		return &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{
				Name: "example", Namespace: "team-a",
				Labels: map[string]string{"team": "a"},
				Annotations: map[string]string{
					oam.AnnotationApplicationUsername: creator,
					oam.AnnotationApplicationGroup:    creatorGroups,
					"note":                            "first",
				},
			},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}},
		}
	}

	update := func(username string, groups ...string) admission.Request {
		return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Update,
			UserInfo:  authv1.UserInfo{Username: username, Groups: groups},
		}}
	}

	DescribeTable("stays as stamped when the update leaves what the Application runs alone",
		func(username string, change func(app *v1beta1.Application)) {
			oldApp, app := stamped(), stamped()
			change(app)

			_, err := handler.handleIdentity(ctx, update(username, "system:serviceaccounts", "kubevela:other"), oldApp, app)
			Expect(err).NotTo(HaveOccurred())
			Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, creator))
			Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationGroup, creatorGroups))
		},
		Entry("the garbage collector drops an owner reference", garbageCollector, func(app *v1beta1.Application) {
			app.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "owner", UID: "1"}}
		}),
		Entry("a controller adds a finalizer", "system:serviceaccount:backup:agent", func(app *v1beta1.Application) {
			app.Finalizers = append(app.Finalizers, "backup.example/hold")
		}),
		Entry("the requester writes the identity annotations themselves", "mallory", func(app *v1beta1.Application) {
			app.Annotations[oam.AnnotationApplicationUsername] = "system:admin"
			app.Annotations[oam.AnnotationApplicationGroup] = "system:masters"
		}),
		Entry("the requester removes the identity annotations", "mallory", func(app *v1beta1.Application) {
			delete(app.Annotations, oam.AnnotationApplicationUsername)
			delete(app.Annotations, oam.AnnotationApplicationGroup)
		}),
		Entry("nothing changes", "bob", func(*v1beta1.Application) {}),
	)

	DescribeTable("becomes the requester's when the update changes what the Application runs",
		func(change func(app *v1beta1.Application)) {
			oldApp, app := stamped(), stamped()
			change(app)

			modified, err := handler.handleIdentity(ctx, update("bob", "kubevela:team-b", "system:authenticated"), oldApp, app)
			Expect(err).NotTo(HaveOccurred())
			Expect(modified).To(BeTrue())
			Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "bob"))
			Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationGroup, "kubevela:team-b"))
		},
		Entry("the spec", func(app *v1beta1.Application) { app.Spec.Components[0].Type = "worker" }),
		Entry("a label", func(app *v1beta1.Application) { app.Labels["team"] = "b" }),
		Entry("an annotation, such as a publish version", func(app *v1beta1.Application) {
			app.Annotations[oam.AnnotationPublishVersion] = "v2"
		}),
		Entry("the spec together with a forged identity", func(app *v1beta1.Application) {
			app.Spec.Components[0].Type = "worker"
			app.Annotations[oam.AnnotationApplicationUsername] = "system:admin"
		}),
	)

	It("leaves an Application stamped before authentication was on without an identity", func() {
		oldApp, app := stamped(), stamped()
		oldApp.Annotations = map[string]string{"note": "first"}
		app.Annotations = map[string]string{"note": "first", oam.AnnotationApplicationUsername: "system:admin"}
		app.Finalizers = []string{"backup.example/hold"}

		modified, err := handler.handleIdentity(ctx, update(garbageCollector), oldApp, app)
		Expect(err).NotTo(HaveOccurred())
		Expect(modified).To(BeTrue())
		Expect(app.Annotations).To(Equal(map[string]string{"note": "first"}))
	})

	It("is the requester's on create", func() {
		app := stamped()
		app.Annotations = nil
		req := update("carol", "kubevela:team-c")
		req.Operation = admissionv1.Create

		_, err := handler.handleIdentity(ctx, req, &v1beta1.Application{}, app)
		Expect(err).NotTo(HaveOccurred())
		Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "carol"))
		Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationGroup, "kubevela:team-c"))
	})
})
