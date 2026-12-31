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

package providers

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/configread"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/config"
)

// A step's vela/config is the reads and the step's own functions, and each
// runs what it names.
func TestAStepsConfigPackageHasTheReadsToo(t *testing.T) {
	own, reads := config.GetProviders(), configread.GetProviders()
	for do := range reads {
		require.NotContains(t, own, do, "a read may not replace a step's function")
	}
	v, err := DefaultCompiler.Get().CompileStringWithOptions(context.Background(), `import "vela/config"
do: {
	Get: config.#Get.#do, List: config.#List.#do, Template: config.#Template.#do, Templates: config.#Templates.#do
	CreateConfig: config.#CreateConfig.#do, ReadConfig: config.#ReadConfig.#do, ListConfig: config.#ListConfig.#do, DeleteConfig: config.#DeleteConfig.#do
}`, cuex.DisableResolveProviderFunctions{})
	require.NoError(t, err)
	fns := withReads(own, reads)
	it, err := v.LookupPath(cue.ParsePath("do")).Fields()
	require.NoError(t, err)
	n := 0
	for it.Next() {
		do, err := it.Value().String()
		require.NoError(t, err, it.Selector())
		require.Contains(t, fns, do, it.Selector())
		n++
	}
	require.Len(t, fns, n)
}
