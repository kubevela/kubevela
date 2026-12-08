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
	"fmt"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/features"
)

// ReaderForApplicationUser returns the reader to read Secrets and ConfigMaps with on an
// Application's behalf. With AuthenticateApplication off that is r itself, the controller's
// own reads, as before. With it on, each Get first asks the API server (a SubjectAccessReview
// created through reviewer) whether u may get the object, and refuses with Forbidden, reading
// nothing, when u may not. The review comes before the read, so a user who may not read an
// object does not learn whether it exists either. A nil or unnamed u is refused outright.
//
// The controller reads with its own, cluster-wide, rights; without this, a user who may
// create Applications but not read a namespace's Secrets could have the controller read them.
func ReaderForApplicationUser(r client.Reader, reviewer client.Client, u user.Info) client.Reader {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		return r
	}
	return &reviewedReader{r: r, reviewer: reviewer, user: u}
}

type reviewedReader struct {
	r        client.Reader
	reviewer client.Client
	user     user.Info
}

func (rr *reviewedReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	var resource string
	switch obj.(type) {
	case *corev1.Secret:
		resource = "secrets"
	case *corev1.ConfigMap:
		resource = "configmaps"
	default:
		return fmt.Errorf("no access review is defined for reading %T on an Application's behalf", obj)
	}
	if rr.user == nil || rr.user.GetName() == "" {
		return fmt.Errorf("refusing to read %s %s/%s: AuthenticateApplication is on but there is no Application user to authorise the read for", resource, key.Namespace, key.Name)
	}
	extra := make(map[string]authorizationv1.ExtraValue, len(rr.user.GetExtra()))
	for k, v := range rr.user.GetExtra() {
		extra[k] = authorizationv1.ExtraValue(v)
	}
	review := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
		User: rr.user.GetName(), Groups: rr.user.GetGroups(), UID: rr.user.GetUID(), Extra: extra,
		ResourceAttributes: &authorizationv1.ResourceAttributes{
			Verb: "get", Version: "v1", Resource: resource, Namespace: key.Namespace, Name: key.Name,
		},
	}}
	// The review is the controller's question about the user, asked with the controller's own
	// rights: the user need not be allowed to create SubjectAccessReviews.
	if err := rr.reviewer.Create(ContextClearUserInfo(ctx), review); err != nil {
		return fmt.Errorf("could not review whether %s may get %s %s/%s: %w", rr.user.GetName(), resource, key.Namespace, key.Name, err)
	}
	if !review.Status.Allowed {
		return apierrors.NewForbidden(schema.GroupResource{Resource: resource}, key.Name,
			fmt.Errorf("the Application's user %q may not get %s in namespace %q", rr.user.GetName(), resource, key.Namespace))
	}
	return rr.r.Get(ctx, key, obj, opts...)
}

func (rr *reviewedReader) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	return fmt.Errorf("listing %T on an Application's behalf is not supported", list)
}
