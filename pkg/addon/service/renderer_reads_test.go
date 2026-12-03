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

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/addon/service/api"
	"github.com/oam-dev/kubevela/pkg/oam"
	velacommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

var errReadBoom = errors.New("boom")

// A failed read of an installed crate is not remembered: the next read in
// the same request asks the cluster again.
func TestInstalledCrateMemoKeepsOnlySuccessfulReads(t *testing.T) {
	member := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "kit-v1-bucket", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{velatypes.LabelDefinitionCrate: "kit", velatypes.LabelDefinitionCrateAPIVersion: "v1"}}}
	failures, lists := 1, 0
	cli := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(member).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			lists++
			if failures > 0 {
				failures--
				return errReadBoom
			}
			return c.List(ctx, list, opts...)
		}}).Build()
	r := &rendererImpl{clusterFn: icHub, cli: cli}
	read := r.installedCrate(withInstalledMemo(context.Background()))

	_, err := read(context.Background(), "kit")
	require.ErrorIs(t, err, errReadBoom)
	got, err := read(context.Background(), "kit")
	require.NoError(t, err, "the failure was not kept")
	require.Len(t, got, 1)
	before := lists
	_, err = read(context.Background(), "kit")
	require.NoError(t, err)
	assert.Equal(t, before, lists, "a successful read is kept")
}

// A render that cannot read the cluster fails, rather than rendering as if
// nothing were installed, naming the read that failed.
func TestARenderFailsWhenTheClusterCannotBeRead(t *testing.T) {
	for name, c := range map[string]struct {
		funcs interceptor.Funcs
		read  string
	}{
		"the addon registries": {funcs: interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errReadBoom
		}}, read: "read the addon registries"},
		"the installed definitions": {funcs: interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errReadBoom
		}}, read: "list ComponentDefinitions"},
	} {
		t.Run(name, func(t *testing.T) {
			r := plannedRenderer(t)
			r.cli = fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithInterceptorFuncs(c.funcs).Build()
			_, err := r.resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
			require.ErrorIs(t, err, errReadBoom)
			assert.Contains(t, err.Error(), c.read)
		})
	}
}
