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
	"errors"
	"testing"

	"github.com/kubevela/pkg/util/compression"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velacommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

// A latest ApplicationRevision whose compressed spec expands past the ceiling (one written before
// an upgrade that brought the ceiling) stops the Application with an error that names the revision
// and the flag that raises the ceiling, and does not suggest deleting anything.
func TestGetLatestAppRevisionNamesTheFlagForARevisionOverTheCeiling(t *testing.T) {
	t.Cleanup(func() {
		require.NoError(t, v1beta1.SetMaxDecompressedSpecBytes(v1beta1.DefaultMaxDecompressedSpecBytes))
	})
	rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "default"}}
	rev.Spec.Application = v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec:       v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "c", Type: "webservice"}}},
	}
	rev.Spec.Compression.SetType(compression.Zstd)
	cli := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(rev).Build()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
	app.Status.LatestRevision = &common.Revision{Name: "app-v1"}
	h := &AppHandler{Client: cli, app: app}

	require.NoError(t, h.getLatestAppRevision(context.Background()), "the revision decodes under the default ceiling")

	require.NoError(t, v1beta1.SetMaxDecompressedSpecBytes(16))
	// The fake client stores the revision as JSON and decodes it into the object read, so the
	// stored form is the compressed payload and the read below meets the ceiling for real: it
	// records the refusal, and the Application it holds reads as empty.
	stored := &v1beta1.ApplicationRevision{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(rev), stored))
	require.NotEmpty(t, stored.Spec.Compression.Data, "the revision is stored compressed")
	require.ErrorIs(t, stored.Spec.DecodeError(), v1beta1.ErrDecompressedSpecTooLarge, "the read is refused by the ceiling")
	require.Empty(t, stored.Spec.Application.Spec.Components)
	h.latestAppRev = nil
	err := h.getLatestAppRevision(context.Background())
	require.Error(t, err)
	require.True(t, errors.Is(err, v1beta1.ErrDecompressedSpecTooLarge))
	require.ErrorContains(t, err, "app-v1")
	require.ErrorContains(t, err, "more than 16 bytes")
	require.ErrorContains(t, err, "--max-decompressed-spec-bytes")
	require.NotContains(t, err.Error(), "kubectl delete")
	require.Nil(t, h.latestAppRev)
}
