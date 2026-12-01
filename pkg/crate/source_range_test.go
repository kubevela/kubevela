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

package crate

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLineSourceTakesARange(t *testing.T) {
	parsed, err := ParseCrate(sourceCrateFS("apiVersion: \"v2\"\nsource: {name: \"kit-defs\", version: \"~2.3.0\"}\n", nil))
	require.NoError(t, err)
	assert.Equal(t, "~2.3.0", parsed.Lines["v2"].Source.Version)
}

func TestResolveSourcesRecordsTheRangeAndWhatItResolvedTo(t *testing.T) {
	parsed, err := ParseCrate(sourceCrateFS("apiVersion: \"v2\"\nsource: {name: \"kit-defs\", version: \"~2.3.0\"}\n", nil))
	require.NoError(t, err)
	fetch := func(_ context.Context, src Source) (*Module, error) {
		assert.Equal(t, "~2.3.0", src.Version, "the fetcher resolves the range")
		return &Module{Name: src.Name, Version: "2.3.4", Revision: "2.3.4@sha256:abc",
			Definitions: []map[string]interface{}{{"kind": "ComponentDefinition", "metadata": map[string]interface{}{"name": "widget"}}}}, nil
	}
	resolved, err := ResolveSources(context.Background(), parsed, fetch)
	require.NoError(t, err)
	assert.Equal(t, Source{Name: "kit-defs", Version: "2.3.4", Range: "~2.3.0", Revision: "2.3.4@sha256:abc"}, *resolved.Lines["v2"].Source)
	assert.Equal(t, "~2.3.0", parsed.Lines["v2"].Source.Version, "the parsed crate is not changed")
}
