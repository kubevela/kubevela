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
	"encoding/json"
	"fmt"

	jsonpatchv5 "github.com/evanphx/json-patch/v5"
	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/auth/signature"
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

var _ = Describe("The signature on the identity an Application runs as", func() {
	const vouched = "kubevela:team-a"

	var (
		handler *MutatingHandler
		keyring *signature.Keyring
	)

	BeforeEach(func() {
		handler = &MutatingHandler{skipUsers: []string{types.VelaCoreName}, Decoder: decoder}
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", features.AuthenticateApplication))).To(Succeed())
		withUser, sign := auth.AuthenticationWithUser, auth.SignIdentity
		auth.AuthenticationWithUser = true
		DeferCleanup(func() { auth.AuthenticationWithUser, auth.SignIdentity = withUser, sign })

		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		var err error
		keyring, err = signature.New(fake.NewClientBuilder().WithScheme(scheme).Build(), "vela-system", true)
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring.Publish(ctx)).To(Succeed())
		auth.SignIdentity = keyring.Sign
	})

	written := func(annotations map[string]string) *v1beta1.Application {
		return &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "example", Namespace: "team-a", Annotations: annotations},
			Spec:       v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}},
		}
	}
	request := func(operation admissionv1.Operation, username string, groups ...string) admission.Request {
		return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: operation, UserInfo: authv1.UserInfo{Username: username, Groups: groups}}}
	}
	// admitted runs app through Handle as req, and returns it as the API server would store it:
	// the webhook's patch applied, then uid given to it. patched is whether there was a patch.
	admitted := func(req admission.Request, oldApp, app *v1beta1.Application, uid k8stypes.UID) (stored *v1beta1.Application, patched bool) {
		raw, err := json.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		req.Object = runtime.RawExtension{Raw: raw}
		if oldApp != nil {
			old, err := json.Marshal(oldApp)
			Expect(err).NotTo(HaveOccurred())
			req.OldObject = runtime.RawExtension{Raw: old}
		}
		resp := handler.Handle(ctx, req)
		Expect(resp.Allowed).To(BeTrue(), "%v", resp.Result)
		if len(resp.Patches) > 0 {
			ops, err := json.Marshal(resp.Patches)
			Expect(err).NotTo(HaveOccurred())
			patch, err := jsonpatchv5.DecodePatch(ops)
			Expect(err).NotTo(HaveOccurred())
			raw, err = patch.Apply(raw)
			Expect(err).NotTo(HaveOccurred())
		}
		stored = &v1beta1.Application{}
		Expect(json.Unmarshal(raw, stored)).To(Succeed())
		stored.UID = uid
		return stored, len(resp.Patches) > 0
	}
	admit := func(req admission.Request, oldApp, app *v1beta1.Application, uid k8stypes.UID) *v1beta1.Application {
		stored, _ := admitted(req, oldApp, app, uid)
		return stored
	}
	// created is an Application alice created through the webhook: stamped and signed.
	created := func() *v1beta1.Application {
		return admit(request(admissionv1.Create, "alice", vouched), nil, written(nil), "")
	}

	It("is made for the requester the webhook stamps", func() {
		app := created()
		Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "alice"))
		Expect(keyring.Verify(ctx, &app.ObjectMeta)).To(BeTrue())
	})

	It("replaces one the requester wrote, along with the identity they wrote", func() {
		app := written(map[string]string{
			oam.AnnotationApplicationUsername:          "system:admin",
			oam.AnnotationApplicationGroup:             "system:masters",
			oam.AnnotationApplicationIdentitySignature: "0123456789abcdef.AAAA",
		})
		app = admit(request(admissionv1.Create, "mallory", "kubevela:team-b"), nil, app, "")
		Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "mallory"))
		Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationGroup, "kubevela:team-b"))
		Expect(keyring.Verify(ctx, &app.ObjectMeta)).To(BeTrue())
	})

	It("is made again for the requester when the update changes what the Application runs", func() {
		oldApp := created()
		app := oldApp.DeepCopy()
		app.Spec.Components[0].Type = "worker"
		app = admit(request(admissionv1.Update, "bob", "kubevela:team-b"), oldApp, app, "")
		Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "bob"))
		Expect(keyring.Verify(ctx, &app.ObjectMeta)).To(BeTrue())
	})

	DescribeTable("stays as it was when the update leaves what the Application runs alone",
		func(change func(app *v1beta1.Application)) {
			oldApp := created()
			app := oldApp.DeepCopy()
			change(app)
			app = admit(request(admissionv1.Update, "mallory", "kubevela:team-b"), oldApp, app, "")
			Expect(app.Annotations).To(Equal(oldApp.Annotations))
			Expect(keyring.Verify(ctx, &app.ObjectMeta)).To(BeTrue())
		},
		Entry("a finalizer is added", func(app *v1beta1.Application) { app.Finalizers = []string{"backup.example/hold"} }),
		Entry("the requester writes a signature", func(app *v1beta1.Application) {
			app.Annotations[oam.AnnotationApplicationIdentitySignature] = "0123456789abcdef.AAAA"
		}),
		Entry("the requester removes the signature", func(app *v1beta1.Application) {
			delete(app.Annotations, oam.AnnotationApplicationIdentitySignature)
		}),
	)

	It("is not added by an update that leaves alone an identity stamped before identities were signed", func() {
		oldApp := written(map[string]string{oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: vouched})
		app := oldApp.DeepCopy()
		app.Finalizers = []string{"backup.example/hold"}
		app = admit(request(admissionv1.Update, "mallory"), oldApp, app, "")
		Expect(app.Annotations).NotTo(HaveKey(oam.AnnotationApplicationIdentitySignature))
	})

	It("is not made for the identity a request under vela-core's own account gives an Application it creates", func() {
		app := written(map[string]string{oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: vouched})
		app, patched := admitted(request(admissionv1.Create, types.VelaCoreName), nil, app, "")
		Expect(patched).To(BeFalse())
		Expect(app.Annotations).NotTo(HaveKey(oam.AnnotationApplicationIdentitySignature))
	})

	It("is not made for whatever identity is there when vela-core updates an Application", func() {
		oldApp := written(map[string]string{oam.AnnotationApplicationUsername: "system:admin", oam.AnnotationApplicationGroup: "system:masters"})
		app := oldApp.DeepCopy()
		app.Finalizers = []string{"resourceTracker.core.oam.dev"}
		app, patched := admitted(request(admissionv1.Update, types.VelaCoreName), oldApp, app, "")
		Expect(patched).To(BeFalse())
		Expect(app.Annotations).NotTo(HaveKey(oam.AnnotationApplicationIdentitySignature))
	})

	It("is left out, and a written one removed, by a webhook that cannot sign", func() {
		auth.SignIdentity = nil
		app := written(map[string]string{oam.AnnotationApplicationIdentitySignature: "0123456789abcdef.AAAA"})
		app = admit(request(admissionv1.Create, "alice", vouched), nil, app, "")
		Expect(app.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "alice"))
		Expect(app.Annotations).NotTo(HaveKey(oam.AnnotationApplicationIdentitySignature))
	})

	Describe("bound to the Application and its spec", func() {
		BeforeEach(func() {
			gate := utilfeature.DefaultMutableFeatureGate.Enabled(features.VerifyApplicationIdentity)
			Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", features.VerifyApplicationIdentity))).To(Succeed())
			DeferCleanup(func() {
				Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=%t", features.VerifyApplicationIdentity, gate))).To(Succeed())
			})
		})

		// readBack is what the controller acts as for app.
		readBack := func(app *v1beta1.Application) string {
			app = app.DeepCopy()
			auth.DropUnboundIdentity(app)
			if !keyring.Verify(ctx, &app.ObjectMeta) {
				return "unsigned"
			}
			return app.Annotations[oam.AnnotationApplicationUsername]
		}
		withSteps := func() *v1beta1.Application {
			app := written(nil)
			app.Spec.Workflow = &v1beta1.Workflow{Steps: []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Type: "deploy"}}}}
			return app
		}

		It("is made over the spec as the webhook leaves it, unnamed steps named", func() {
			stored := admit(request(admissionv1.Create, "alice", vouched), nil, withSteps(), "uid-1")
			Expect(stored.Spec.Workflow.Steps[0].Name).To(Equal("step-0"))
			Expect(keyring.VerifyApplication(ctx, stored)).To(BeTrue())
			Expect(readBack(stored)).To(Equal("alice"))
		})

		It("binds the UID of the stored Application on an honest edit", func() {
			stored := admit(request(admissionv1.Create, "alice", vouched), nil, withSteps(), "uid-1")
			edited := stored.DeepCopy()
			edited.Spec.Components[0].Type = "worker"
			again := admit(request(admissionv1.Update, "bob", vouched), stored, edited, "uid-1")
			Expect(readBack(again)).To(Equal("bob"))

			recreated := again.DeepCopy()
			recreated.UID = "uid-2"
			Expect(readBack(recreated)).To(Equal("unsigned"), "pasted on an Application of the same name created again")
		})

		It("still holds after a label or annotation edit by anyone", func() {
			stored := admit(request(admissionv1.Create, "alice", vouched), nil, withSteps(), "uid-1")
			edited := stored.DeepCopy()
			edited.Labels = map[string]string{"team": "a"}
			Expect(readBack(admit(request(admissionv1.Update, "bob", vouched), stored, edited, "uid-1"))).To(Equal("bob"))
			byCore := stored.DeepCopy()
			byCore.Annotations["app.oam.dev/note"] = "written by the controller"
			Expect(readBack(admit(request(admissionv1.Update, types.VelaCoreName), stored, byCore, "uid-1"))).To(Equal("alice"))
		})

		It("no longer holds once a write the webhook does not stamp changes the spec", func() {
			stored := admit(request(admissionv1.Create, "alice", vouched), nil, withSteps(), "uid-1")
			edited := stored.DeepCopy()
			edited.Spec.Components[0].Type = "privileged-job"
			byCore := admit(request(admissionv1.Update, types.VelaCoreName), stored, edited, "uid-1")
			Expect(byCore.Annotations[oam.AnnotationApplicationIdentitySignature]).
				To(Equal(stored.Annotations[oam.AnnotationApplicationIdentitySignature]), "kept as it was")
			Expect(readBack(byCore)).To(Equal("unsigned"))

			bypassed := stored.DeepCopy() // written with the webhook out of the way
			bypassed.Spec.Components[0].Type = "privileged-job"
			Expect(readBack(bypassed)).To(Equal("unsigned"))
		})
	})
})
