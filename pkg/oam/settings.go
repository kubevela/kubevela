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

import "strconv"

// The controller settings other processes need to resolve types as vela-core does, keyed by
// vela-core's flag names.
const (
	SettingLegacyDefinitionRevisionPins = "legacy-definition-revision-pins"
	SettingAllowCrateRevisionPins       = "allow-crate-revision-pins"
	SettingApplicationDefaultAutoUpdate = "application-default-auto-update"
)

func settingVars() map[string]*bool {
	return map[string]*bool{
		SettingLegacyDefinitionRevisionPins: &LegacyDefinitionRevisionPins,
		SettingAllowCrateRevisionPins:       &AllowCrateRevisionPins,
		SettingApplicationDefaultAutoUpdate: &ApplicationDefaultAutoUpdate,
	}
}

// Settings are this process's values of those settings, "true" or "false".
func Settings() map[string]string {
	out := map[string]string{}
	for name, v := range settingVars() {
		out[name] = strconv.FormatBool(*v)
	}
	return out
}

// UseSettings sets each setting in published, except those keep reports true for, such as one
// set by a flag. A setting published as other than "true" or "false" is left as it is.
func UseSettings(published map[string]string, keep func(name string) bool) {
	for name, v := range settingVars() {
		value := published[name]
		if (value != "true" && value != "false") || (keep != nil && keep(name)) {
			continue
		}
		*v = value == "true"
	}
}
