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

package resourcetracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"testing"

	"github.com/kubevela/pkg/util/compression"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// NoteRecordRefused writes the note with a patch of the annotation alone, once, and keeps it in
// memory when the patch fails.
func TestNoteRecordRefused(t *testing.T) {
	ctx := context.Background()
	refusal := &RecordRefusedError{Tracker: "rt-root", Size: 20, Records: 2, Limit: 16}
	r := require.New(t)
	var patches int
	fail := false
	cli := fake.NewClientBuilder().WithScheme(testScheme).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			patches++
			if fail {
				return errors.New("patch refused")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	rt := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: "rt"}}
	r.NoError(cli.Create(ctx, rt))
	r.NoError(NoteRecordRefused(ctx, cli, rt, refusal))
	r.NoError(NoteRecordRefused(ctx, cli, rt, refusal))
	r.Equal(1, patches, "noted once")
	got := &v1beta1.ResourceTracker{}
	r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(rt), got))
	r.Contains(got.GetAnnotations()[oam.AnnotationRecordRefused], "rt-root would have recorded 20 bytes, more than the 16 bytes")
	r.Equal(got.ResourceVersion, rt.ResourceVersion, "the tracker in memory is the stored one")

	fail = true
	other := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: "rt-other"}}
	r.NoError(cli.Create(ctx, other))
	r.ErrorContains(NoteRecordRefused(ctx, cli, other, refusal), "patch refused")
	r.Contains(other.GetAnnotations(), oam.AnnotationRecordRefused, "kept in memory for this reconcile")
}

func TestRecordAndDeleteManifestsInResourceTracker(t *testing.T) {
	r := require.New(t)
	cli := fake.NewClientBuilder().WithScheme(testScheme).Build()
	rt := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: "rt"}}
	r.NoError(cli.Create(context.Background(), rt))
	n := 10
	var objs []*unstructured.Unstructured
	for i := 0; i < n; i++ {
		obj := &unstructured.Unstructured{}
		obj.SetName(fmt.Sprintf("workload-%d", i))
		objs = append(objs, obj)
		r.NoError(RecordManifestsInResourceTracker(context.Background(), cli, rt, []*unstructured.Unstructured{obj}, rand.Int()%2 == 0, false, ""))
	}
	rand.Shuffle(len(objs), func(i, j int) { objs[i], objs[j] = objs[j], objs[i] })
	for i := 0; i < n; i++ {
		r.NoError(DeletedManifestInResourceTracker(context.Background(), cli, rt, objs[i], true))
		r.Equal(n-i-1, len(rt.Spec.ManagedResources))
	}
}

// testScheme is the library's own: client-go's types plus core.oam.dev, rather than
// KubeVela's full pkg/utils/common.Scheme (which imports this package's configuration).
var testScheme = func() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	_ = v1beta1.AddToScheme(s)
	return s
}()

// A compressed tracker whose records would decode past the ceiling is refused before it is
// written, and the records just added are taken back, so the tracker in memory matches the stored
// one. An uncompressed tracker is not decoded through the ceiling, so it is not refused.
func TestRecordRefusesATrackerPastTheCeiling(t *testing.T) {
	t.Cleanup(func() {
		require.NoError(t, v1beta1.SetMaxDecompressedSpecBytes(v1beta1.DefaultMaxDecompressedSpecBytes))
	})
	ctx := context.Background()
	manifest := func(name string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion("v1")
		obj.SetKind("ConfigMap")
		obj.SetName(name)
		obj.SetNamespace("default")
		return obj
	}
	for _, ct := range []compression.Type{compression.Gzip, compression.Zstd} {
		t.Run(string(ct), func(t *testing.T) {
			r := require.New(t)
			r.NoError(v1beta1.SetMaxDecompressedSpecBytes(v1beta1.DefaultMaxDecompressedSpecBytes))
			cli := fake.NewClientBuilder().WithScheme(testScheme).Build()
			rt := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: "rt-" + string(ct)}}
			rt.Spec.Compression.Type = ct
			r.NoError(cli.Create(ctx, rt))
			r.NoError(RecordManifestsInResourceTracker(ctx, cli, rt, []*unstructured.Unstructured{manifest("a")}, false, false, ""))
			stored, err := json.Marshal(rt.Spec.ManagedResources)
			r.NoError(err)

			r.NoError(v1beta1.SetMaxDecompressedSpecBytes(int64(len(stored)) + 1))
			err = RecordManifestsInResourceTracker(ctx, cli, rt, []*unstructured.Unstructured{manifest("b")}, false, false, "")
			r.ErrorContains(err, "ResourceTracker "+rt.Name+" would record")
			r.ErrorContains(err, fmt.Sprintf("more than the %d bytes", len(stored)+1))
			r.ErrorContains(err, MaxDecompressedSpecBytesFlag)
			r.Len(rt.Spec.ManagedResources, 1, "the refused record is taken back")
			got := &v1beta1.ResourceTracker{}
			r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(rt), got))
			r.Len(got.Spec.ManagedResources, 1, "nothing is written")

			var refusal *RecordRefusedError
			r.True(errors.As(err, &refusal), "the refusal is typed")
			r.Equal(int64(len(stored))+1, refusal.Limit)
		})
	}
	t.Run("uncompressed", func(t *testing.T) {
		r := require.New(t)
		r.NoError(v1beta1.SetMaxDecompressedSpecBytes(16))
		cli := fake.NewClientBuilder().WithScheme(testScheme).Build()
		rt := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: "rt-plain"}}
		r.NoError(cli.Create(ctx, rt))
		r.NoError(RecordManifestsInResourceTracker(ctx, cli, rt, []*unstructured.Unstructured{manifest("a"), manifest("b")}, false, false, ""))
		r.Len(rt.Spec.ManagedResources, 2)
	})
}

// A tracker that cannot be decoded is refused with the remedy for its reason, and never with
// deleting it.
func TestCheckDecodedNamesTheRemedy(t *testing.T) {
	r := require.New(t)
	r.NoError(CheckDecoded(&v1beta1.ResourceTracker{}))
	rt := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: "big"}}
	rt.Spec.UndecodedReason = "the zstd compressed data expands to more than 1024 bytes, the most a spec may hold"
	err := CheckDecoded(rt)
	r.ErrorIs(err, v1beta1.ErrDecompressedSpecTooLarge)
	r.ErrorContains(err, "ResourceTracker big")
	r.ErrorContains(err, MaxDecompressedSpecBytesFlag)
	r.ErrorContains(err, "Do not delete the tracker")
	rt.Spec.UndecodedReason = "cannot decode the gzip compressed data: unexpected EOF"
	err = CheckDecoded(rt)
	r.NotErrorIs(err, v1beta1.ErrDecompressedSpecTooLarge)
	r.ErrorContains(err, "restore its spec.compression from a backup")
	r.NotContains(err.Error(), MaxDecompressedSpecBytesFlag)
}

// undecodableTracker is a zstd tracker that was read with a decode refusal recorded: it reads as
// one that records nothing, and its stored records are written back as they were read.
func undecodableTracker(name string) *v1beta1.ResourceTracker {
	rt := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: name, Finalizers: []string{Finalizer}}}
	rt.Spec.Compression.Type = compression.Zstd
	rt.Spec.UndecodedReason = "zstd data decodes to more than 16 bytes, " + v1beta1.ErrDecompressedSpecTooLarge.Error()
	return rt
}

// updateCounter is a fake client that counts the Update calls it is sent and fails them when fail
// is set.
func updateCounter(t *testing.T, fail *bool, objs ...client.Object) (client.Client, *int) {
	t.Helper()
	n := 0
	cli := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(objs...).WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			n++
			if fail != nil && *fail {
				return errors.New("conflict")
			}
			return c.Update(ctx, obj, opts...)
		},
	}).Build()
	return cli, &n
}

// A tracker read as undecodable is never written: written, a change such as its finalizer's
// removal would have the API server delete it, leaving every resource it records untracked, and
// records added or removed in memory would be dropped, as its stored records are written back as
// they were read. Update, RecordManifestsInResourceTracker and DeletedManifestInResourceTracker
// refuse it with the decode error before sending anything.
func TestAnUndecodableTrackerIsNeverWritten(t *testing.T) {
	ctx := context.Background()
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind("ConfigMap")
	obj.SetName("a")

	rt := undecodableTracker("rt")
	cli, updates := updateCounter(t, nil, rt.DeepCopy())
	rt.Finalizers = nil // the finalizer's removal, as garbage collection makes it
	err := Update(ctx, cli, rt)
	require.ErrorIs(t, err, v1beta1.ErrDecompressedSpecTooLarge)
	require.ErrorContains(t, err, "Do not delete the tracker")

	err = RecordManifestsInResourceTracker(ctx, cli, undecodableTracker("rt"), []*unstructured.Unstructured{obj}, false, false, "")
	require.ErrorIs(t, err, v1beta1.ErrDecompressedSpecTooLarge)
	err = DeletedManifestInResourceTracker(ctx, cli, undecodableTracker("rt"), obj, false)
	require.ErrorIs(t, err, v1beta1.ErrDecompressedSpecTooLarge)
	require.Zero(t, *updates, "nothing is sent to the API server")
}

// A deletion that is not written (refused before the write, or failed by the API server) leaves
// the tracker in memory as it was: the record is still there, so a retry deletes it again and
// writes it, instead of finding it already gone and writing nothing.
func TestADeletionThatIsNotWrittenLeavesTheTrackerAsItWas(t *testing.T) {
	ctx := context.Background()
	manifest := func(name string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion("v1")
		obj.SetKind("ConfigMap")
		obj.SetName(name)
		obj.SetNamespace("default")
		return obj
	}
	for _, remove := range []bool{true, false} {
		t.Run(fmt.Sprintf("remove=%v", remove), func(t *testing.T) {
			fail := false
			cli, updates := updateCounter(t, &fail)
			rt := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: "rt"}}
			require.NoError(t, cli.Create(ctx, rt))
			require.NoError(t, RecordManifestsInResourceTracker(ctx, cli, rt, []*unstructured.Unstructured{manifest("a"), manifest("b"), manifest("c")}, false, false, ""))
			before := rt.DeepCopy()

			fail = true
			require.Error(t, DeletedManifestInResourceTracker(ctx, cli, rt, manifest("a"), remove))
			require.Equal(t, before.Spec.ManagedResources, rt.Spec.ManagedResources, "the failed deletion is taken back")

			fail = false
			require.NoError(t, DeletedManifestInResourceTracker(ctx, cli, rt, manifest("a"), remove))
			require.Equal(t, 3, *updates, "the retry writes the deletion")
			got := &v1beta1.ResourceTracker{}
			require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(rt), got))
			if remove {
				require.Len(t, got.Spec.ManagedResources, 2)
			} else {
				require.True(t, got.Spec.ManagedResources[0].Deleted)
			}
		})
	}
}

// A record that is not written because the API server fails the write is taken back too, as one
// the ceiling refuses is.
func TestARecordThatIsNotWrittenIsTakenBack(t *testing.T) {
	ctx := context.Background()
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind("ConfigMap")
	obj.SetName("a")
	fail := true
	cli, _ := updateCounter(t, &fail)
	rt := &v1beta1.ResourceTracker{ObjectMeta: v1.ObjectMeta{Name: "rt"}}
	require.NoError(t, cli.Create(ctx, rt))
	require.Error(t, RecordManifestsInResourceTracker(ctx, cli, rt, []*unstructured.Unstructured{obj}, false, false, ""))
	require.Empty(t, rt.Spec.ManagedResources)
}
