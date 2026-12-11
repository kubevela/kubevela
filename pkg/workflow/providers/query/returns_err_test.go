/*
 Copyright 2026. The KubeVela Authors.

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

package query

import (
	"context"
	"errors"
	"testing"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	oamprovidertypes "github.com/oam-dev/kubevela/pkg/workflow/providers/types"
)

// A failed read is reported by the Go side in $returns.err, so $returns of every function that
// reports it that way has to allow the field: with it missing, the caller gets
// "$returns.err: field not allowed" instead of the error, even in a view that handles err itself.
func TestAFailedReadIsReportedInReturnsErr(t *testing.T) {
	const readFailure = "the API server is unavailable"

	failingClient := fake.NewClientBuilder().WithScheme(common.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New(readFailure)
		},
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New(readFailure)
		},
	}).Build()

	compiler := cuex.NewCompilerWithInternalPackages(
		runtime.Must(cuexruntime.NewInternalPackage("query", GetTemplate(), GetProviders())),
	)
	ctx := oamprovidertypes.WithRuntimeParams(context.Background(), oamprovidertypes.RuntimeParams{KubeClient: failingClient})

	const app = `{name: "demo", namespace: "default"}`
	for name, call := range map[string]string{
		"ListResourcesInApp":   `query.#ListResourcesInApp & {$params: app: ` + app + `}`,
		"ListAppliedResources": `query.#ListAppliedResources & {$params: app: ` + app + `}`,
		"CollectPods":          `query.#CollectPods & {$params: app: {name: "demo", namespace: "default", filter: {kind: "Pod", apiVersion: "v1"}, withTree: true}}`,
		"CollectServices":      `query.#CollectServices & {$params: app: {name: "demo", namespace: "default", filter: {kind: "Service", apiVersion: "v1"}, withTree: true}}`,
		"SearchEvents":         `query.#SearchEvents & {$params: {cluster: "", value: {apiVersion: "v1", kind: "Pod", metadata: {name: "p", namespace: "default"}}}}`,
		// #GetApplicationTree reads $params and returns $returns since #7872; its $returns allows err.
		"GetApplicationTree": `query.#GetApplicationTree & {$params: app: ` + app + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			// the view handles err itself, as the shipped views do
			src := "import \"vela/query\"\n\nr: " + call + "\n\nif r.$returns.err != _|_ {\n\tstatus: error: r.$returns.err\n}\n"
			v, err := compiler.CompileString(ctx, src)
			require.NoError(t, err)
			require.NoError(t, v.Err())
			got, err := v.LookupPath(cue.ParsePath("status.error")).String()
			require.NoError(t, err)
			require.Contains(t, got, readFailure)
		})
	}
}

// A read that succeeds leaves $returns.err out, so a caller checking for it sees no error.
func TestASuccessfulReadLeavesReturnsErrOut(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"}}
	healthyClient := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(app).Build()

	compiler := cuex.NewCompilerWithInternalPackages(
		runtime.Must(cuexruntime.NewInternalPackage("query", GetTemplate(), GetProviders())),
	)
	ctx := oamprovidertypes.WithRuntimeParams(context.Background(), oamprovidertypes.RuntimeParams{KubeClient: healthyClient})

	for name, call := range map[string]string{
		"ListResourcesInApp":   `query.#ListResourcesInApp & {$params: app: {name: "demo", namespace: "default"}}`,
		"ListAppliedResources": `query.#ListAppliedResources & {$params: app: {name: "demo", namespace: "default"}}`,
		"CollectPods":          `query.#CollectPods & {$params: app: {name: "demo", namespace: "default", filter: {kind: "Pod", apiVersion: "v1"}, withTree: true}}`,
		"CollectServices":      `query.#CollectServices & {$params: app: {name: "demo", namespace: "default", filter: {kind: "Service", apiVersion: "v1"}, withTree: true}}`,
	} {
		t.Run(name, func(t *testing.T) {
			v, err := compiler.CompileString(ctx, "import \"vela/query\"\n\nr: "+call+"\n")
			require.NoError(t, err)
			require.NoError(t, v.Err())
			require.False(t, v.LookupPath(cue.ParsePath("r.$returns.err")).Exists())
		})
	}
}
