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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/auth/signature"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// The render ValidateComponents runs reads ref-objects as the user the Application runs as. With
// a signature that is not bound to the Application, that is the default user, as in the controller.
var _ = Describe("The render that validates an Application's components", func() {
	var (
		keyring *signature.Keyring
		h       *ValidatingHandler
		readAs  []string
	)

	BeforeEach(func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.VerifyApplicationIdentity, true)
		withUser, defaultUser, verify := auth.AuthenticationWithUser, auth.AuthenticationDefaultUser, auth.VerifyIdentity
		auth.AuthenticationWithUser, auth.AuthenticationDefaultUser = true, "kubevela:vela-core"
		DeferCleanup(func() {
			auth.AuthenticationWithUser, auth.AuthenticationDefaultUser, auth.VerifyIdentity = withUser, defaultUser, verify
		})

		keysScheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(keysScheme)).To(Succeed())
		var err error
		keyring, err = signature.New(fake.NewClientBuilder().WithScheme(keysScheme).Build(), "vela-system", true)
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring.Publish(context.Background())).To(Succeed())
		auth.VerifyIdentity = func(m *metav1.ObjectMeta) bool { return keyring.Verify(context.Background(), m) }

		mapper := meta.NewDefaultRESTMapper(nil)
		mapper.Add(corev1.SchemeGroupVersion.WithKind("ConfigMap"), meta.RESTScopeNamespace)
		readAs = nil
		h = &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithRESTMapper(mapper).
			WithObjects(
				&v1beta1.ComponentDefinition{
					ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.RefObjectsComponentType, Namespace: oam.SystemDefinitionNamespace},
					Spec: v1beta1.ComponentDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{
						Template: "parameter: {objects: [...{...}]}\noutput: parameter.objects[0]"}}},
				},
				// The step the default workflow deploys with.
				&v1beta1.WorkflowStepDefinition{
					ObjectMeta: metav1.ObjectMeta{Name: "deploy", Namespace: oam.SystemDefinitionNamespace},
					Spec:       v1beta1.WorkflowStepDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: "parameter: {...}"}}},
				},
				&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "team-a"}},
			).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == "ConfigMap" {
						name := ""
						if who, ok := request.UserFrom(ctx); ok {
							name = who.GetName()
						}
						readAs = append(readAs, name)
					}
					return c.Get(ctx, key, obj, opts...)
				},
			}).Build()}
	})

	// signed is alice's Application with a ref-objects component, signed by the webhook.
	signed := func() *v1beta1.Application {
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "example", Namespace: "team-a", UID: "uid-1",
				Annotations: map[string]string{oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: "kubevela:team-a"}},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
				Name: "settings", Type: v1alpha1.RefObjectsComponentType,
				Properties: &runtime.RawExtension{Raw: []byte(`{"objects":[{"resource":"configmap","name":"settings"}]}`)},
			}}},
		}
		keyring.Sign(&app.ObjectMeta, &app.Spec, app.UID)
		return app
	}

	It("reads ref-objects as the identity a bound signature vouches for", func() {
		Expect(h.ValidateComponents(context.Background(), signed())).To(BeEmpty())
		Expect(readAs).NotTo(BeEmpty())
		Expect(readAs).To(HaveEach("alice"))
	})

	It("reads ref-objects as the default user when the signature is not bound, and leaves the admitted object as it is", func() {
		app := signed()
		app.UID = "uid-2" // the signature pasted on an Application of the same name created again
		Expect(h.ValidateComponents(context.Background(), app)).To(BeEmpty())
		Expect(readAs).NotTo(BeEmpty())
		Expect(readAs).To(HaveEach("kubevela:vela-core"))
		Expect(app.Annotations).To(HaveKey(oam.AnnotationApplicationIdentitySignature))
	})
})
