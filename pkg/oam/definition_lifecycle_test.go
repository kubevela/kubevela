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

package oam

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLifecycleOf(t *testing.T) {
	cases := map[string]struct {
		labels, annotations map[string]string
		want                DefinitionLifecycle
	}{
		"current": {want: DefinitionLifecycle{}},
		// The older label only ever warned, so it still only warns.
		"the older label": {labels: map[string]string{"custom.definition.oam.dev/deprecated": "true"}, want: DefinitionLifecycle{Deprecated: true, Permitted: true}},
		"the older label with the label": {
			labels: map[string]string{"custom.definition.oam.dev/deprecated": "true", "definition.oam.dev/deprecated": "true"},
			want:   DefinitionLifecycle{Deprecated: true},
		},
		"the label":              {labels: map[string]string{"definition.oam.dev/deprecated": "true"}, want: DefinitionLifecycle{Deprecated: true}},
		"a label set to false":   {labels: map[string]string{"definition.oam.dev/deprecated": "false"}, want: DefinitionLifecycle{}},
		"deprecated by an addon": {annotations: map[string]string{"definition.oam.dev/deprecated-by": "addon:x@2.0.0"}, want: DefinitionLifecycle{Deprecated: true, By: "addon:x@2.0.0"}},
		"deprecated by a crate":  {annotations: map[string]string{"definition.oam.dev/deprecated-by": "crate:x@2.0.0"}, want: DefinitionLifecycle{Deprecated: true, By: "crate:x@2.0.0"}},
		// The pre-release key was never released, so it is not read.
		"the pre-release key": {annotations: map[string]string{"addons.oam.dev/deprecated-by": "x@2.0.0"}, want: DefinitionLifecycle{}},
		"permitted": {
			labels: map[string]string{"definition.oam.dev/deprecated": "true", "definition.oam.dev/permit-deprecated-usage": "true"},
			want:   DefinitionLifecycle{Deprecated: true, Permitted: true},
		},
		"retired": {labels: map[string]string{"definition.oam.dev/retired": "true"}, want: DefinitionLifecycle{Retired: true}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, LifecycleOf(tc.labels, tc.annotations))
		})
	}
}

func TestDeprecatedBy(t *testing.T) {
	assert.Equal(t, "addon:kit@1.0.0", DeprecatedByAddon("kit", "1.0.0"))
	assert.Equal(t, "crate:kit@1.0.0", DeprecatedByCrate("kit", "1.0.0"))
	assert.Equal(t, "addon kit@1.0.0", DefinitionLifecycle{By: "addon:kit@1.0.0"}.ByText())
	assert.Equal(t, "crate kit@1.0.0", DefinitionLifecycle{By: "crate:kit@1.0.0"}.ByText())
	assert.Equal(t, "kit@1.0.0", DefinitionLifecycle{By: "kit@1.0.0"}.ByText())
}
