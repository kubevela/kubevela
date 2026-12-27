/*
Copyright 2022 The KubeVela Authors.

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

package addon

import (
	"strings"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// AddonSecPrefix is the prefix for secret of addons
const AddonSecPrefix = "addon-secret-"

// Addon2SecName returns the secret name that contains addon arguments
func Addon2SecName(addonName string) string {
	if addonName == "" {
		return ""
	}

	return AddonSecPrefix + addonName
}

// AddonAppPrefix is the prefix for corresponding Application of an addon
const AddonAppPrefix = "addon-"

// Addon2AppName return the app name that represents the addon
func Addon2AppName(addonName string) string {
	if addonName == "" {
		return ""
	}

	return AddonAppPrefix + addonName
}

// AppName2Addon converts an addon app name to the actual addon name
// If it is not a addon app name, empty string is returned.
func AppName2Addon(appName string) string {
	if !strings.HasPrefix(appName, AddonAppPrefix) {
		return ""
	}

	return appName[len(AddonAppPrefix):]
}

// AddonApplications picks out of apps, all in one namespace, the Application
// each addon is installed as. What an addon renders carries its labels too, a
// crate's Application included, so the name decides: addon-<name>, or <name>
// alone for an addon KubeVela 1.1 installed.
func AddonApplications(apps []v1beta1.Application) []*v1beta1.Application {
	current := map[string]bool{}
	for i := range apps {
		if name := apps[i].Labels[oam.LabelAddonName]; name != "" && apps[i].Name == Addon2AppName(name) {
			current[name] = true
		}
	}
	var own []*v1beta1.Application
	for i := range apps {
		name := apps[i].Labels[oam.LabelAddonName]
		if name == "" {
			continue
		}
		if apps[i].Name == Addon2AppName(name) || (apps[i].Name == name && !current[name]) {
			own = append(own, &apps[i])
		}
	}
	return own
}
