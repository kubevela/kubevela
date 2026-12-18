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

package appfile

import (
	"context"
	"testing"

	monitorContext "github.com/kubevela/pkg/monitor/context"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

type callerKey struct{}

// The components of an Appfile render on its Context, so an Appfile read from a
// revision carries the caller's, as one read from a live Application does: a
// dry-run marks its context so a chart is rendered client-side, not installed.
func TestAnAppfileFromARevisionRendersOnTheCallersContext(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	ctx := context.WithValue(context.Background(), callerKey{}, "dry-run")

	t.Run("a pinned Application", func(t *testing.T) {
		app := pinnedApp()
		p := &Parser{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(revisionFor(app)).Build()}
		af, err := p.GenerateAppFile(ctx, app)
		require.NoError(t, err)
		require.Equal(t, "shop-v3", af.AppRevisionName, "rendered from the revision")
		require.NotNil(t, af.Context)
		require.Equal(t, "dry-run", af.Context.Value(callerKey{}))
	})

	t.Run("a revision", func(t *testing.T) {
		af, err := NewApplicationParser(nil).GenerateAppFileFromRevision(ctx, revisionFor(pinnedApp()))
		require.NoError(t, err)
		require.NotNil(t, af.Context)
		require.Equal(t, "dry-run", af.Context.Value(callerKey{}))
	})

	t.Run("a revision read under a monitor context", func(t *testing.T) {
		mon := monitorContext.NewTraceContext(ctx, "")
		af, err := NewApplicationParser(nil).GenerateAppFileFromRevision(mon, revisionFor(pinnedApp()))
		require.NoError(t, err)
		require.Equal(t, mon.GetContext(), af.Context, "the monitor's own context, as GenerateAppFileFromApp takes it")
	})
}
