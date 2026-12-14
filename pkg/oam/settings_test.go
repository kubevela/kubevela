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

func TestSettings(t *testing.T) {
	legacy, crate, auto := LegacyDefinitionRevisionPins, AllowCrateRevisionPins, ApplicationDefaultAutoUpdate
	t.Cleanup(func() {
		LegacyDefinitionRevisionPins, AllowCrateRevisionPins, ApplicationDefaultAutoUpdate = legacy, crate, auto
	})
	LegacyDefinitionRevisionPins, AllowCrateRevisionPins, ApplicationDefaultAutoUpdate = false, true, false
	assert.Equal(t, map[string]string{
		SettingLegacyDefinitionRevisionPins: "false",
		SettingAllowCrateRevisionPins:       "true",
		SettingApplicationDefaultAutoUpdate: "false",
	}, Settings())

	UseSettings(map[string]string{
		SettingLegacyDefinitionRevisionPins: "true",
		SettingAllowCrateRevisionPins:       "false",
		SettingApplicationDefaultAutoUpdate: "maybe",
	}, func(name string) bool { return name == SettingAllowCrateRevisionPins })
	assert.True(t, LegacyDefinitionRevisionPins, "a published setting is used")
	assert.True(t, AllowCrateRevisionPins, "a kept setting stays")
	assert.False(t, ApplicationDefaultAutoUpdate, "a value that is not a bool is ignored")

	UseSettings(map[string]string{SettingApplicationDefaultAutoUpdate: "1", SettingLegacyDefinitionRevisionPins: "F"}, nil)
	assert.False(t, ApplicationDefaultAutoUpdate, "only \"true\" and \"false\" are settings")
	assert.True(t, LegacyDefinitionRevisionPins, "only \"true\" and \"false\" are settings")

	UseSettings(nil, nil)
	assert.True(t, LegacyDefinitionRevisionPins, "nothing published changes nothing")
}
