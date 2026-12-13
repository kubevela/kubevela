/*
Copyright 2021 The KubeVela Authors.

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

package appkeeper

import (
	"context"
	"fmt"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apicommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

func TestCreateAndListResourceTrackers(t *testing.T) {
	r := require.New(t)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := &v1beta1.Application{
		ObjectMeta: v1.ObjectMeta{Name: "app", Namespace: "namespace", UID: types.UID("uid")},
	}
	rootRT, err := CreateRootResourceTracker(context.Background(), cli, app)
	r.NoError(err)
	crRT, err := CreateComponentRevisionResourceTracker(context.Background(), cli, app)
	r.NoError(err)
	var versionedRTs []*v1beta1.ResourceTracker
	for i := 0; i < 10; i++ {
		app.Status.LatestRevision = &apicommon.Revision{Name: fmt.Sprintf("app-v%d", i)}
		app.Generation = int64(i + 1)
		currentRT, err := CreateCurrentResourceTracker(context.Background(), cli, app)
		r.NoError(err)
		versionedRTs = append(versionedRTs, currentRT)
	}
	legacyRT := &v1beta1.ResourceTracker{
		ObjectMeta: v1.ObjectMeta{
			Name: "legacy-rt",
			Labels: map[string]string{
				oam.LabelAppName:      app.Name,
				oam.LabelAppNamespace: app.Namespace,
			},
		},
	}
	r.NoError(cli.Create(context.Background(), legacyRT))
	_rootRT, _currentRT, _historyRTs, _crRT, err := ListApplicationResourceTrackers(context.Background(), cli, app)
	r.NoError(err)
	r.Equal(rootRT, _rootRT)
	r.Equal(versionedRTs[len(versionedRTs)-1], _currentRT)
	r.Equal(versionedRTs[0:len(versionedRTs)-1], _historyRTs)
	r.Equal(crRT, _crRT)
	badRT := &v1beta1.ResourceTracker{
		ObjectMeta: v1.ObjectMeta{
			Name: "bad-rt",
			Labels: map[string]string{
				oam.LabelAppName:      app.Name,
				oam.LabelAppNamespace: app.Namespace,
				oam.LabelAppUID:       "bad-uid",
			},
		},
	}
	r.NoError(cli.Create(context.Background(), badRT))
	_, _, _, _, err = ListApplicationResourceTrackers(context.Background(), cli, app)
	r.Error(err)
	for _, says := range []string{
		"ResourceTracker bad-rt belongs to an earlier Application " + app.Namespace + "/" + app.Name + " (uid bad-uid)",
		"a restore that included ResourceTrackers",
		"kubectl label resourcetracker bad-rt app.oam.dev/uid-",
		`kubectl patch resourcetracker bad-rt --type merge -p '{"metadata":{"finalizers":null}}'`,
	} {
		r.Contains(err.Error(), says)
	}
}

func TestPublishedVersion(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := &v1beta1.Application{
		ObjectMeta: v1.ObjectMeta{Name: "app", Namespace: "namespace", UID: types.UID("uid"), Generation: int64(1)},
	}
	meta.AddAnnotations(app, map[string]string{oam.AnnotationPublishVersion: "publish-version-v1"})
	rt1, err := CreateCurrentResourceTracker(ctx, cli, app)
	r.NoError(err)
	app.SetGeneration(int64(2))
	// The same publishVersion names the same tracker: the Application's own, so it is adopted
	// rather than failing on AlreadyExists.
	adopted, err := CreateCurrentResourceTracker(ctx, cli, app)
	r.NoError(err)
	r.Equal(rt1.Name, adopted.Name)
	app.SetGeneration(int64(3))
	app.Annotations[oam.AnnotationPublishVersion] = "publish-version-v2"
	_, err = CreateCurrentResourceTracker(ctx, cli, app)
	r.NoError(err)
	app.SetGeneration(int64(4))
	app.Annotations[oam.AnnotationPublishVersion] = "publish-version-v3"
	_, err = CreateCurrentResourceTracker(ctx, cli, app)
	r.NoError(err)
	app.SetGeneration(int64(5))
	_, currentRT, historyRTs, _, err := ListApplicationResourceTrackers(ctx, cli, app)
	r.NoError(err)
	r.Equal(int64(4), currentRT.Spec.ApplicationGeneration)
	r.Equal(2, len(historyRTs))
	// use old publish version, check conflict
	app.SetGeneration(int64(6))
	app.Annotations[oam.AnnotationPublishVersion] = "publish-version-v2"
	_, _, _, _, err = ListApplicationResourceTrackers(ctx, cli, app)
	r.Error(err)
	r.Contains(err.Error(), "in-use and outdated")
	// use old deleted publish version, check no conflict
	rt1.SetFinalizers([]string{})
	r.NoError(cli.Update(ctx, rt1))
	r.NoError(cli.Delete(ctx, rt1))
	app.SetGeneration(int64(7))
	app.Annotations[oam.AnnotationPublishVersion] = "publish-version-v1"
	_, currentRT, historyRTs, _, err = ListApplicationResourceTrackers(ctx, cli, app)
	r.NoError(err)
	r.Nil(currentRT)
	r.Equal(2, len(historyRTs))
}

func TestListApplicationResourceTrackers(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	rt := &unstructured.Unstructured{}
	rt.SetGroupVersionKind(applicationResourceTrackerGroupVersionKind)
	rt.SetName("rt")
	rt.SetNamespace("example")
	rt.SetLabels(map[string]string{oam.LabelAppName: "app"})
	cli := &clientWithoutRTPermission{Client: fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(rt).Build()}
	app := &v1beta1.Application{}
	app.SetName("app")
	app.SetNamespace("example")
	_, err := listApplicationResourceTrackers(ctx, cli, app)
	r.NotNil(err)
	r.Contains(err.Error(), "no permission for ResourceTracker and vela-prism is not serving ApplicationResourceTracker")
	cli.recognizeApplicationResourceTracker = true
	rts, err := listApplicationResourceTrackers(ctx, cli, app)
	r.NoError(err)
	r.Equal(len(rts), 1)
	r.Equal(rts[0].Name, "rt-example")
}

type clientWithoutRTPermission struct {
	client.Client
	recognizeApplicationResourceTracker bool
}

func (c *clientWithoutRTPermission) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, isRTList := list.(*v1beta1.ResourceTrackerList); isRTList {
		return errors.NewForbidden(schema.GroupResource{}, "", nil)
	}
	if unsList, isUnsList := list.(*unstructured.UnstructuredList); isUnsList && unsList.GetKind() == applicationResourceTrackerGroupVersionKind.Kind && !c.recognizeApplicationResourceTracker {
		return &apimeta.NoKindMatchError{}
	}
	return c.Client.List(ctx, list, opts...)
}

// Application tracker helpers for these tests, over resourcetracker.CreateTracker.
func CreateRootResourceTracker(ctx context.Context, cli client.Client, app *v1beta1.Application) (*v1beta1.ResourceTracker, error) {
	return resourcetracker.CreateTracker(ctx, cli, NewAppResourceTracker(app), v1beta1.ResourceTrackerTypeRoot)
}

func CreateCurrentResourceTracker(ctx context.Context, cli client.Client, app *v1beta1.Application) (*v1beta1.ResourceTracker, error) {
	return resourcetracker.CreateTracker(ctx, cli, NewAppResourceTracker(app), v1beta1.ResourceTrackerTypeVersioned)
}

func CreateComponentRevisionResourceTracker(ctx context.Context, cli client.Client, app *v1beta1.Application) (*v1beta1.ResourceTracker, error) {
	return resourcetracker.CreateTracker(ctx, cli, NewAppResourceTracker(app), v1beta1.ResourceTrackerTypeComponentRevision)
}

// countingClient records writes so a test can assert a path performs none.
type countingClient struct {
	client.Client
	updates int
}

func (c *countingClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	c.updates++
	return c.Client.Update(ctx, obj, opts...)
}

func (c *countingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	c.updates++
	return c.Client.Patch(ctx, obj, patch, opts...)
}

// Without permission on ResourceTrackers the trackers come from vela-prism, as projections
// of ApplicationResourceTracker: they are not writable objects, and their names are rewritten.
// Building a keeper over them (vela delete --force does) must not try to label them.
func TestKeeperOverPrismTrackersWritesNothing(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	projection := &unstructured.Unstructured{}
	projection.SetGroupVersionKind(applicationResourceTrackerGroupVersionKind)
	projection.SetName("app-v1")
	projection.SetNamespace("example")
	projection.SetLabels(map[string]string{oam.LabelAppName: "app", oam.LabelAppNamespace: "example"})
	r.NoError(unstructured.SetNestedField(projection.Object, "versioned", "spec", "type"))
	r.NoError(unstructured.SetNestedField(projection.Object, int64(1), "spec", "applicationGeneration"))
	counting := &countingClient{Client: fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(projection).Build()}
	cli := &clientWithoutRTPermission{Client: counting, recognizeApplicationResourceTracker: true}

	app := &v1beta1.Application{}
	app.SetName("app")
	app.SetNamespace("example")
	app.SetGeneration(1)
	_, err := New(ctx, cli, app)
	r.NoError(err)
	r.Zero(counting.updates, "a read-only view of trackers is never written back")
}

// A tracker whose compressed resources cannot be decoded stops the listing with an error that
// names the tracker and says how to recover. One over the ceiling names the flag that raises it,
// and neither suggests deleting the tracker, which would leave what it records untracked.
func TestListApplicationResourceTrackersNamesTheRemedyForAnUndecodableTracker(t *testing.T) {
	for name, tc := range map[string]struct {
		reason string
		says   string
	}{
		"over the ceiling": {"the zstd compressed data expands to more than 67108864 bytes, the most a spec may hold", "raise vela-core's --max-decompressed-spec-bytes"},
		"corrupt":          {"cannot decode the zstd compressed data: invalid input", "restore its spec.compression from a backup"},
	} {
		t.Run(name, func(t *testing.T) {
			r := require.New(t)
			app := &v1beta1.Application{ObjectMeta: v1.ObjectMeta{Name: "app", Namespace: "namespace", UID: types.UID("uid")}}
			base := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
			rt, err := CreateRootResourceTracker(context.Background(), base, app)
			r.NoError(err)
			cli := &undecodableTrackerClient{Client: base, name: rt.Name, reason: tc.reason}
			_, _, _, _, err = ListApplicationResourceTrackers(context.Background(), cli, app)
			r.Error(err)
			r.Contains(err.Error(), rt.Name)
			r.Contains(err.Error(), tc.reason)
			r.Contains(err.Error(), tc.says)
			r.Contains(err.Error(), "untracked")
			r.NotContains(err.Error(), "kubectl delete resourcetracker")
			r.NotContains(err.Error(), "finalizers")
		})
	}
}

// undecodableTrackerClient lists the named tracker as one whose compressed spec failed to decode.
type undecodableTrackerClient struct {
	client.Client
	name, reason string
}

func (c *undecodableTrackerClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := c.Client.List(ctx, list, opts...); err != nil {
		return err
	}
	if rts, ok := list.(*v1beta1.ResourceTrackerList); ok {
		for i := range rts.Items {
			if rts.Items[i].Name == c.name {
				rts.Items[i].Spec.UndecodedReason = c.reason
			}
		}
	}
	return nil
}

// An Application in namespace "a" with publishVersion "v1-team" names its tracker exactly as
// generation 1 of the same-named Application in namespace "team-a" does. The second one still
// gets a tracker, under a name of its own, finds it as its current tracker, and leaves the
// first one's alone.
func TestATrackerNameSquattedFromAnotherNamespaceDoesNotBlockTheApplication(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	attacker := &v1beta1.Application{ObjectMeta: v1.ObjectMeta{Name: "web", Namespace: "a", UID: "uid-attacker", Generation: 1,
		Annotations: map[string]string{oam.AnnotationPublishVersion: "v1-team"}}}
	victim := &v1beta1.Application{ObjectMeta: v1.ObjectMeta{Name: "web", Namespace: "team-a", UID: "uid-victim", Generation: 1}}

	squatted, err := CreateCurrentResourceTracker(ctx, cli, attacker)
	r.NoError(err)
	r.Equal("web-v1-team-a", squatted.Name)

	rt, err := CreateCurrentResourceTracker(ctx, cli, victim)
	r.NoError(err, "the victim is not blocked")
	r.NotEqual(squatted.Name, rt.Name)

	_, current, _, _, err := ListApplicationResourceTrackers(ctx, cli, victim)
	r.NoError(err)
	r.Equal(rt.Name, current.Name)
	_, attackerCurrent, _, _, err := ListApplicationResourceTrackers(ctx, cli, attacker)
	r.NoError(err)
	r.Equal(squatted.Name, attackerCurrent.Name, "the attacker's tracker is its own and untouched")
}

// When the create finds the owner's own tracker already holding the name (it raced a cache that
// had not seen it), that tracker is checked to decode like a new one before it is returned.
func TestAnAdoptedTrackerIsCheckedToDecode(t *testing.T) {
	r := require.New(t)
	app := &v1beta1.Application{ObjectMeta: v1.ObjectMeta{Name: "app", Namespace: "namespace", UID: types.UID("uid")}}
	base := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	rt, err := CreateRootResourceTracker(context.Background(), base, app)
	r.NoError(err)

	again, err := CreateRootResourceTracker(context.Background(), base, app)
	r.NoError(err, "the owner's own tracker is adopted")
	r.Equal(rt.Name, again.Name)

	cli := &undecodableGetClient{Client: base, name: rt.Name, reason: "cannot decode the zstd compressed data: invalid input"}
	_, err = CreateRootResourceTracker(context.Background(), cli, app)
	r.Error(err)
	r.Contains(err.Error(), rt.Name)
	r.Contains(err.Error(), "invalid input")
}

// undecodableGetClient reads the named tracker as one whose compressed spec failed to decode.
type undecodableGetClient struct {
	client.Client
	name, reason string
}

func (c *undecodableGetClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if rt, ok := obj.(*v1beta1.ResourceTracker); ok && rt.Name == c.name {
		rt.Spec.UndecodedReason = c.reason
	}
	return nil
}
