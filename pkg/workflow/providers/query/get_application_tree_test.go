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

package query_test

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/workflow/providers"
	oamprovidertypes "github.com/oam-dev/kubevela/pkg/workflow/providers/types"
)

// TestQueryGetApplicationTreeTakesParamsAndReturns pins that vela/query's #GetApplicationTree
// is written like the rest of the package: the app goes in $params and the tree comes back in
// $returns, which is what the Go function behind it reads and fills.
func TestQueryGetApplicationTreeTakesParamsAndReturns(t *testing.T) {
	var appKeys []string
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).
		WithObjects(&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"}}).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*v1beta1.Application); ok {
					appKeys = append(appKeys, key.String())
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
	ctx := oamprovidertypes.WithRuntimeParams(context.Background(), oamprovidertypes.RuntimeParams{KubeClient: cli})

	v, err := providers.DefaultCompiler.Get().CompileString(ctx, `
import "vela/query"

response: query.#GetApplicationTree & {$params: app: {name: "demo", namespace: "default"}}
`)
	require.NoError(t, err)

	// The Go function read the application the caller named, not an empty one.
	assert.Equal(t, []string{"default/demo"}, appKeys)

	// The template, not the caller, asks for the resource tree.
	withTree := v.LookupPath(cue.ParsePath("response.$params.app.withTree"))
	require.True(t, withTree.Exists(), "the template should set withTree in $params.app")
	tree, err := withTree.Bool()
	require.NoError(t, err)
	assert.True(t, tree)

	// The result lands where the template declares it, with no error.
	assert.True(t, v.LookupPath(cue.ParsePath("response.$returns.list")).Exists(), "response.$returns.list should be set")
	assert.False(t, v.LookupPath(cue.ParsePath("response.$returns.err")).Exists(), "response.$returns.err should not be set")
}

// TestQueryGetApplicationTreeReturnsErr pins that a failed read comes back in $returns.err, not
// as a CUE "field not allowed" error that hides the real cause.
func TestQueryGetApplicationTreeReturnsErr(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	ctx := oamprovidertypes.WithRuntimeParams(context.Background(), oamprovidertypes.RuntimeParams{KubeClient: cli})

	v, err := providers.DefaultCompiler.Get().CompileString(ctx, `
import "vela/query"

response: query.#GetApplicationTree & {$params: app: {name: "missing", namespace: "default"}}
`)
	require.NoError(t, err)

	msg, err := v.LookupPath(cue.ParsePath("response.$returns.err")).String()
	require.NoError(t, err)
	assert.Contains(t, msg, "not found")
}
