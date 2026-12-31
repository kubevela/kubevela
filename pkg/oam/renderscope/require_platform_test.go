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

package renderscope

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequirePlatform(t *testing.T) {
	component := func(ns string) DefinitionRef {
		return DefinitionRef{Kind: "ComponentDefinition", Name: "web", Namespace: ns}
	}
	source := func(ns string) *DefinitionRef {
		return &DefinitionRef{Kind: "SourceDefinition", Name: "fleet", Namespace: ns}
	}
	for name, tc := range map[string]struct {
		definition DefinitionRef
		reader     *DefinitionRef
		refusal    string
	}{
		"a platform definition":                        {definition: component("vela-system")},
		"a tenant definition":                          {definition: component("team-a"), refusal: "ComponentDefinition web (namespace team-a) may not call vela/cluster"},
		"no definition recorded":                       {refusal: "may not call vela/cluster"},
		"a tenant source behind a platform definition": {definition: component("vela-system"), reader: source("team-a"), refusal: "SourceDefinition fleet (namespace team-a) may not call vela/cluster"},
		"a source of unknown namespace":                {definition: component("vela-system"), reader: source(""), refusal: "SourceDefinition fleet may not call vela/cluster"},
		"a platform source behind a tenant definition": {definition: component("team-a"), reader: source("vela-system")},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := WithAppNamespace(context.Background(), "team-a")
			if tc.definition != (DefinitionRef{}) {
				ctx = WithDefinition(ctx, tc.definition)
			}
			if tc.reader != nil {
				ctx = WithReader(ctx, *tc.reader)
			}
			err := RequirePlatform(ctx, "vela/cluster")
			if tc.refusal == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.refusal)
			require.ErrorContains(t, err, "only definitions installed in vela-system may")
		})
	}
}

func TestRequirePlatformWithoutAScope(t *testing.T) {
	require.NoError(t, RequirePlatform(context.Background(), "vela/cluster"), "the CLI")
	SetScopeRequired(true)
	t.Cleanup(func() { SetScopeRequired(false) })
	require.ErrorContains(t, RequirePlatform(context.Background(), "vela/cluster"), "outside an Application render")
}
