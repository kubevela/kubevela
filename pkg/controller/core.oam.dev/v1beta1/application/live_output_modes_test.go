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

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// The live workload is read in every authentication mode, acting as whoever the
// resource keeper writes as: no one (vela-core itself) with authentication off,
// the default user with authentication.withUser off, the recorded user with it on.
// The tracker check holds only with authentication on: with it off the
// controller reads cluster-wide anyway, and the check would only break traits.
func TestReadTrackedWorkloadAuthModes(t *testing.T) {
	const asController = "" // no Impersonate-User header: vela-core's own identity
	cases := map[string]struct {
		authenticate, withUser bool
		username               string
		untracked              bool
		wantUser               string
	}{
		"auth off, no user recorded: read as vela-core": {
			wantUser: asController,
		},
		"auth off, untracked: read as before, with no tracker check": {
			untracked: true,
			wantUser:  asController,
		},
		"auth off, user recorded: read as that user, as writes are": {
			username: "bob",
			wantUser: "bob",
		},
		"auth on, withUser off: read as the default user": {
			authenticate: true,
			username:     "bob",
			wantUser:     user.Anonymous,
		},
		"auth on, withUser off, untracked: not read": {
			authenticate: true,
			untracked:    true,
		},
		"auth on, withUser on, user recorded: read as that user": {
			authenticate: true, withUser: true,
			username: "bob",
			wantUser: "bob",
		},
		"auth on, withUser on, no user recorded: read as the default user": {
			authenticate: true, withUser: true,
			wantUser: user.Anonymous,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, tc.authenticate)
			oldWithUser, oldDefault := auth.AuthenticationWithUser, auth.AuthenticationDefaultUser
			auth.AuthenticationWithUser, auth.AuthenticationDefaultUser = tc.withUser, user.Anonymous
			t.Cleanup(func() { auth.AuthenticationWithUser, auth.AuthenticationDefaultUser = oldWithUser, oldDefault })

			var reads []string
			cli := fake.NewClientBuilder().WithScheme(common2.Scheme).
				WithObjects(configMap("team-b", "shop", nil)).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						// The same test the impersonating round tripper makes.
						reads = append(reads, namedUser(ctx))
						return c.Get(ctx, key, obj, opts...)
					},
				}).Build()

			annotations := map[string]string{}
			if tc.username != "" {
				annotations[oam.AnnotationApplicationUsername] = tc.username
			}
			app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-b", Annotations: annotations}}
			var tracked []v1beta1.ManagedResource
			if !tc.untracked {
				tracked = []v1beta1.ManagedResource{trackedConfigMap("shop", "", "team-b", "shop")}
			}
			h := &AppHandler{Client: cli, app: app, resourceKeeper: componentReadsKeeper{managed: tracked}}

			workload := &unstructured.Unstructured{}
			workload.SetAPIVersion("v1")
			workload.SetKind("ConfigMap")
			workload.SetName("shop")
			ctxData := &velaprocess.ContextData{AppName: "shop", CompName: "shop", Namespace: "team-b", Cluster: "local"}

			out, refused, err := h.readTrackedWorkload(context.Background(), appfile.NewBasicContext(*ctxData, nil), workload, ctxData)
			require.NoError(t, err)
			if tc.untracked && tc.authenticate {
				require.Nil(t, out)
				require.Equal(t, liveOutputNotRecorded, refused)
				require.Empty(t, reads)
				return
			}
			require.NotNil(t, out, "the live workload must still reach context.output")
			require.Empty(t, refused)
			require.Equal(t, []string{tc.wantUser}, reads)

			// The resource keeper's dispatch writes with auth.ContextWithUserInfo,
			// the same function: the read never acts as anyone the writes do not.
			require.Equal(t, namedUser(auth.ContextWithUserInfo(context.Background(), app)), reads[0])
		})
	}
}

// namedUser is the user the impersonating round tripper acts as for ctx: the
// context's user when it has a name, else "" (vela-core's own identity).
func namedUser(ctx context.Context) string {
	if u, ok := request.UserFrom(ctx); ok && u != nil {
		return u.GetName()
	}
	return ""
}
