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

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/cue/definition"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
)

// The bounded admission child fills in supplied parameters as admission does,
// and must make no requests doing so: under WithoutProviderFunctions the
// template's provider calls are left unresolved. Resolved, this one is refused
// (a read with no render scope recorded), the compile fails and nothing is
// filled in. Component templates cannot import vela/http, so the call is a
// kube read.
func TestValidationParamsResolvesNoProvidersWithoutProviderFunctions(t *testing.T) {
	wl := &Component{Name: "c", Type: "webservice", Params: map[string]any{},
		FullTemplate: &Template{TemplateStr: `import "vela/kube"
r: kube.#Get & {$params: {resource: {apiVersion: "v1", kind: "Secret", metadata: {name: "s", namespace: "kube-system"}}}}
parameter: {mode: "a" | "b"}
output: {apiVersion: "v1", kind: "ConfigMap"}
`}}
	data := func(ctx context.Context) velaprocess.ContextData {
		return velaprocess.ContextData{AppName: "app", CompName: "c", Namespace: "default", Ctx: ctx}
	}
	skip, params := ValidationParams(wl, []string{"mode"}, data(definition.WithoutProviderFunctions(context.Background())))
	require.False(t, skip)
	require.Equal(t, "a", params["mode"])

	_, params = ValidationParams(wl, []string{"mode"}, data(context.Background()))
	require.NotContains(t, params, "mode", "the provider call was not resolved in-process")
}
