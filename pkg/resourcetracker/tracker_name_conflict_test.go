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

package resourcetracker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Tracker names join tenant-chosen strings with "-" in a cluster-wide namespace for names, so
// another owner can take a name first: namespace "team" with name "a-backend" names its root
// tracker exactly as namespace "team-a" with name "backend" does. The owner that finds its name
// taken by a tracker of another owner gets a name of its own instead of being blocked, and
// never adopts the foreign tracker.
func TestATrackerNameTakenByAnotherOwnerGetsAFallbackName(t *testing.T) {
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(testScheme).Build()
	attacker := NewBase(Owner{Kind: "Component", Namespace: "team", Name: "a-backend", UID: "uid-attacker", Generation: 1})
	victim := NewBase(Owner{Kind: "Component", Namespace: "team-a", Name: "backend", UID: "uid-victim", Generation: 1})

	squatted, err := CreateTracker(ctx, cli, attacker, v1beta1.ResourceTrackerTypeRoot)
	require.NoError(t, err)
	require.Equal(t, "team-a-backend", squatted.Name)

	rt, err := CreateTracker(ctx, cli, victim, v1beta1.ResourceTrackerTypeRoot)
	require.NoError(t, err, "the victim is not blocked")
	require.NotEqual(t, squatted.Name, rt.Name)
	require.True(t, strings.HasPrefix(rt.Name, "team-a-backend-"), rt.Name)
	require.Equal(t, "uid-victim", rt.Labels[oam.LabelOwnerUID])

	foreign := &v1beta1.ResourceTracker{}
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Name: squatted.Name}, foreign))
	require.Equal(t, "uid-attacker", foreign.Labels[oam.LabelOwnerUID], "the foreign tracker is left as it was")

	trackers, err := victim.LoadTrackers(ctx, cli)
	require.NoError(t, err)
	require.Equal(t, rt.Name, trackers.Root.Name, "trackers are found by label, so the fallback name is the victim's root")

	again, err := CreateTracker(ctx, cli, victim, v1beta1.ResourceTrackerTypeRoot)
	require.NoError(t, err, "a second create (a cache behind the first) lands on the same fallback and adopts it")
	require.Equal(t, rt.Name, again.Name)
}

// A tracker of the same owner, already created (the cache had not seen it yet), is adopted.
func TestAnOwnersOwnTrackerIsAdoptedOnAlreadyExists(t *testing.T) {
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(testScheme).Build()
	owner := NewBase(Owner{Kind: "Component", Namespace: "team-a", Name: "backend", UID: "uid-1", Generation: 2})
	first, err := CreateTracker(ctx, cli, owner, v1beta1.ResourceTrackerTypeVersioned)
	require.NoError(t, err)
	second, err := CreateTracker(ctx, cli, owner, v1beta1.ResourceTrackerTypeVersioned)
	require.NoError(t, err)
	require.Equal(t, first.Name, second.Name)
}

// A tracker of an earlier owner with the same kind, namespace and name (another uid) is not a
// name squat: it is reported, as listing reports it, rather than worked around.
func TestATrackerOfAnEarlierIncarnationIsNotWorkedAround(t *testing.T) {
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(testScheme).Build()
	dead := NewBase(Owner{Kind: "Component", Namespace: "team-a", Name: "backend", UID: "uid-dead", Generation: 1})
	_, err := CreateTracker(ctx, cli, dead, v1beta1.ResourceTrackerTypeRoot)
	require.NoError(t, err)
	recreated := NewBase(Owner{Kind: "Component", Namespace: "team-a", Name: "backend", UID: "uid-new", Generation: 1})
	_, err = CreateTracker(ctx, cli, recreated, v1beta1.ResourceTrackerTypeRoot)
	require.ErrorContains(t, err, "uid-dead")
}

// The fallback name stays a valid object name however long the original is.
func TestFallbackTrackerNameIsValid(t *testing.T) {
	long := strings.Repeat("a", 253)
	name := fallbackTrackerName(long, "Component/team-a/backend", "uid-1", v1beta1.ResourceTrackerTypeRoot)
	require.LessOrEqual(t, len(name), 253)
	require.Empty(t, validation.IsDNS1123Subdomain(name))
	require.NotEqual(t, name, fallbackTrackerName(long, "Component/team-b/backend", "uid-2", v1beta1.ResourceTrackerTypeRoot))
}

// A create that fails for any other reason persisted nothing, and callers cache what
// CreateTracker returns, so it returns no tracker with the error.
func TestAFailedCreateReturnsNoTracker(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(testScheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			return errors.New("quota exceeded")
		},
	}).Build()
	owner := NewBase(Owner{Kind: "Component", Namespace: "team-a", Name: "backend", UID: "uid-1", Generation: 1})
	rt, err := CreateTracker(context.Background(), cli, owner, v1beta1.ResourceTrackerTypeRoot)
	require.ErrorContains(t, err, "quota exceeded")
	require.Nil(t, rt)
}

// A tracker holding the name that the owner's cached client cannot see (it is in another
// shard's cache) is read from the API server, so the owner takes its fallback name.
func TestATrackerNameHeldOutsideTheCacheIsReadUncached(t *testing.T) {
	ctx := context.Background()
	apiServer := fake.NewClientBuilder().WithScheme(testScheme).Build()
	other := NewBase(Owner{Kind: "Component", Namespace: "team", Name: "a-backend", UID: "uid-other", Generation: 1})
	_, err := CreateTracker(ctx, apiServer, other, v1beta1.ResourceTrackerTypeRoot)
	require.NoError(t, err)
	cached := interceptor.NewClient(apiServer, interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return apierrors.NewNotFound(v1beta1.SchemeGroupVersion.WithResource("resourcetrackers").GroupResource(), "")
		},
	})
	prev := APIReader
	t.Cleanup(func() { APIReader = prev })

	owner := NewBase(Owner{Kind: "Component", Namespace: "team-a", Name: "backend", UID: "uid-1", Generation: 1})
	APIReader = apiServer
	rt, err := CreateTracker(ctx, cached, owner, v1beta1.ResourceTrackerTypeRoot)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(rt.Name, "team-a-backend-"), rt.Name)

	// The owner's own tracker the cache has not seen yet is still adopted.
	again, err := CreateTracker(ctx, cached, owner, v1beta1.ResourceTrackerTypeRoot)
	require.NoError(t, err)
	require.Equal(t, rt.Name, again.Name)
}
