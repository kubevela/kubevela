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
	"testing"

	"github.com/kubevela/pkg/util/singleton"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Under AuthenticateApplication the fingerprint reads a valuesFrom Secret only when the
// Application's user may: a digest of a Secret is still derived from it.
func TestComputeValuesFromContentFingerprint_ReviewsReadsForTheApplicationUser(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	withUser := auth.AuthenticationWithUser
	auth.AuthenticationWithUser = true
	t.Cleanup(func() { auth.AuthenticationWithUser = withUser })

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	allowed := false
	var reviewedFor string
	base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "sec", Namespace: "ns1"},
		Data:       map[string][]byte{"values.yaml": []byte("password: hunter2\n")},
	}).Build()
	t.Cleanup(func() { singleton.KubeClient.Set(nil) })
	singleton.KubeClient.Set(interceptor.NewClient(base, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if r, ok := obj.(*authorizationv1.SubjectAccessReview); ok {
				reviewedFor = r.Spec.User
				r.Status.Allowed = allowed
				return nil
			}
			return c.Create(ctx, obj, opts...)
		},
	}))

	app := newAppWithSecretValuesFrom(t, "app1", "ns1", "sec", "")
	app.Annotations = map[string]string{oam.AnnotationApplicationUsername: "alice"}

	got, err := computeValuesFromContentFingerprint(context.Background(), app)
	if !apierrors.IsForbidden(errorsCause(err)) {
		t.Fatalf("want Forbidden for a Secret alice may not read, got fingerprint %q err %v", got, err)
	}
	if reviewedFor != "alice" {
		t.Fatalf("the read was reviewed for %q, want alice", reviewedFor)
	}

	allowed = true
	if got, err = computeValuesFromContentFingerprint(context.Background(), app); err != nil || got == "" {
		t.Fatalf("want a fingerprint once alice may read the Secret, got %q err %v", got, err)
	}
}

func errorsCause(err error) error {
	for err != nil {
		if apierrors.IsForbidden(err) {
			return err
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return err
		}
		err = u.Unwrap()
	}
	return nil
}
