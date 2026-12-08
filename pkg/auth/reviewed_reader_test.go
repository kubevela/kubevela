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

package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/kubernetes/scheme"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/pkg/features"
)

// reviewedCluster holds a Secret and a ConfigMap named "open" and "closed" in team-a, and
// answers reviews: alice may get "open" objects only. Only the controller may create reviews:
// one created while impersonating a user is refused, as it would be for most tenants.
func reviewedCluster(t *testing.T) (client.Client, *[]authorizationv1.ResourceAttributes) {
	t.Helper()
	var reviews []authorizationv1.ResourceAttributes
	base := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "open", Namespace: "team-a"}, Data: map[string][]byte{"k": []byte("v")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "closed", Namespace: "team-a"}, Data: map[string][]byte{"k": []byte("v")}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "closed", Namespace: "team-a"}, Data: map[string]string{"k": "v"}},
	).Build()
	cli := interceptor.NewClient(base, interceptor.Funcs{
		Create: func(ctx context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
			if u, ok := request.UserFrom(ctx); ok && u != nil && u.GetName() != "" {
				return apierrors.NewForbidden(authorizationv1.Resource("subjectaccessreviews"), "", errors.New(u.GetName()+" may not create reviews"))
			}
			review, ok := obj.(*authorizationv1.SubjectAccessReview)
			if !ok {
				return errors.New("not a review")
			}
			reviews = append(reviews, *review.Spec.ResourceAttributes)
			review.Status.Allowed = review.Spec.User == "alice" && review.Spec.ResourceAttributes.Name == "open"
			return nil
		},
	})
	return cli, &reviews
}

func TestReaderForApplicationUserGateOff(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, false)
	cli, reviews := reviewedCluster(t)
	r := ReaderForApplicationUser(cli, cli, &user.DefaultInfo{Name: "alice"})
	require.NoError(t, r.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "closed"}, &corev1.Secret{}))
	require.Empty(t, *reviews, "with the gate off the read is the controller's, as before")
}

func TestReaderForApplicationUserReviewsEachRead(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	cli, reviews := reviewedCluster(t)
	r := ReaderForApplicationUser(cli, cli, &user.DefaultInfo{Name: "alice"})
	ctx := context.Background()

	s := &corev1.Secret{}
	require.NoError(t, r.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "open"}, s))
	require.Equal(t, "v", string(s.Data["k"]))

	s = &corev1.Secret{}
	err := r.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "closed"}, s)
	require.True(t, apierrors.IsForbidden(err), "want Forbidden, got %v", err)
	require.Contains(t, err.Error(), `alice`)
	require.Empty(t, s.Data, "a refused read returns nothing")

	err = r.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "closed"}, &corev1.ConfigMap{})
	require.True(t, apierrors.IsForbidden(err), "want Forbidden, got %v", err)

	require.Equal(t, []authorizationv1.ResourceAttributes{
		{Verb: "get", Version: "v1", Resource: "secrets", Namespace: "team-a", Name: "open"},
		{Verb: "get", Version: "v1", Resource: "secrets", Namespace: "team-a", Name: "closed"},
		{Verb: "get", Version: "v1", Resource: "configmaps", Namespace: "team-a", Name: "closed"},
	}, *reviews)
}

// The read is made in a render acting as the Application's user; the review that authorises it
// is the controller's, so the user need not be allowed to create reviews.
func TestReaderForApplicationUserReviewsAsTheController(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	cli, reviews := reviewedCluster(t)
	alice := &user.DefaultInfo{Name: "alice"}
	ctx := request.WithUser(context.Background(), alice)
	require.NoError(t, ReaderForApplicationUser(cli, cli, alice).Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "open"}, &corev1.Secret{}))
	require.Len(t, *reviews, 1)
}

// A missing object is reported as missing only to a user who may read it.
func TestReaderForApplicationUserReviewsBeforeNotFound(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	cli, _ := reviewedCluster(t)
	err := ReaderForApplicationUser(cli, cli, &user.DefaultInfo{Name: "bob"}).Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "absent"}, &corev1.Secret{})
	require.True(t, apierrors.IsForbidden(err), "want Forbidden, got %v", err)
}

func TestReaderForApplicationUserWithoutUser(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	cli, reviews := reviewedCluster(t)
	for _, u := range []user.Info{nil, &user.DefaultInfo{}} {
		err := ReaderForApplicationUser(cli, cli, u).Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "open"}, &corev1.Secret{})
		require.Error(t, err)
		require.Contains(t, err.Error(), "no Application user")
	}
	require.Empty(t, *reviews)
}

func TestReaderForApplicationUserRefusesOtherKinds(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	cli, _ := reviewedCluster(t)
	r := ReaderForApplicationUser(cli, cli, &user.DefaultInfo{Name: "alice"})
	require.Error(t, r.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "open"}, &corev1.Pod{}))
	require.Error(t, r.List(context.Background(), &corev1.SecretList{}))
}
