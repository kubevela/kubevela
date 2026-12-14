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

package resourcekeeper

import (
	"context"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// The keeper's ResourceTracker is the keeper's own record. Removing a stale entry runs
// after StateKeep has taken on the Application user's identity, so it must drop that
// identity the way record() does: a user without rights on ResourceTrackers would
// otherwise get a 403, leave the record in place and fail StateKeep again on every run.
func TestStaleRecordRemovalRunsAsTheKeeper(t *testing.T) {
	var (
		updated bool
		as      user.Info = &user.DefaultInfo{Name: "unset"}
	)
	cli := &test.MockClient{
		MockUpdate: func(ctx context.Context, _ client.Object, _ ...client.UpdateOption) error {
			updated = true
			as, _ = request.UserFrom(ctx)
			return nil
		},
	}
	h := &resourceKeeper{Client: cli}

	rt := &v1beta1.ResourceTracker{ObjectMeta: metav1.ObjectMeta{Name: "app-v1-default", UID: "uid-1"}}
	mr := v1beta1.ManagedResource{
		Cluster:    "",
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Name:       "gone",
		Namespace:  "default",
	}

	ctx := request.WithUser(context.Background(), &user.DefaultInfo{Name: "app-user"})
	// The write itself is not under test; only who it goes out as.
	_ = h.cleanupStaleEntries(ctx, []staleEntry{{mr: mr, rt: rt}})

	if !updated {
		t.Fatal("the stale record was not written back to the resourcetracker")
	}
	if as != nil {
		t.Fatalf("the removal ran as %q, want the keeper", as.GetName())
	}
}
