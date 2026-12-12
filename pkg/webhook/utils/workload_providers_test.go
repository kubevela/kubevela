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

package utils

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// Component and trait templates, and default-scope and tenant policies, may
// not write to the cluster or reach the network: a template that tries is
// refused when its definition is applied, not on its first render.
func TestWorkloadAndTenantPolicyTemplatesCannotWriteOrReachTheNetwork(t *testing.T) {
	ctx := context.Background()
	const out = "\noutput: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: \"x\"}\nparameter: {}\n"
	for name, tmpl := range map[string]string{
		"kube.#Apply": "import \"vela/kube\"\n_w: kube.#Apply & {$params: resource: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: \"x\"}}" + out,
		"kube.#Patch": "import \"vela/kube\"\n_w: kube.#Patch & {$params: {resource: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: \"x\"}, patch: {}}}" + out,
		"vela/http":   "import \"vela/http\"\n_h: http.#Do & {$params: {method: \"GET\", url: \"https://example.com\"}}" + out,
		"vela/config": "import \"vela/config\"\n_c: config.#ImageRegistry & {}" + out,
		// refused at import, so the body does not matter
		"vela/registry": "import \"vela/registry\"\n_r: registry" + out,
	} {
		err := ValidateCuexTemplate(ctx, tmpl)
		require.Error(t, err, name)
		require.NotContains(t, err.Error(), "SourceDefinition", "%s: this release line has no SourceDefinitions", name)
		for _, scope := range []v1beta1.PolicyScope{v1beta1.DefaultScope, v1beta1.ApplicationScope} {
			_, err := CompilePolicyTemplate(ctx, scope, "team-a", tmpl)
			require.Error(t, err, "%s in a %s policy outside vela-system", name, scope)
		}
	}
	// reads keep their schema, so existing templates still compile; calls are
	// refused at render unless --legacy-workload-read-providers allows them
	require.NoError(t, ValidateCuexTemplate(ctx, "import \"vela/kube\"\n_r: kube.#Get & {$params: resource: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: {name: \"x\", namespace: \"y\"}}}"+out))
}
