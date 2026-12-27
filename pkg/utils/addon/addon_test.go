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
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestAddon2AppName(t *testing.T) {
	assert.Equal(t, Addon2AppName(""), "")
	assert.Equal(t, Addon2AppName("fluxcd"), AddonAppPrefix+"fluxcd")
}

func TestAddon2SecName(t *testing.T) {
	assert.Equal(t, Addon2SecName(""), "")
	assert.Equal(t, Addon2SecName("fluxcd"), AddonSecPrefix+"fluxcd")
}

func TestAppName2Addon(t *testing.T) {
	assert.Equal(t, AppName2Addon("some"), "")
	assert.Equal(t, AppName2Addon(""), "")
	assert.Equal(t, AppName2Addon(AddonAppPrefix+"fluxcd"), "fluxcd")
}

func TestAddonApplications(t *testing.T) {
	app := func(name, addon string) v1beta1.Application {
		a := v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if addon != "" {
			a.Labels = map[string]string{oam.LabelAddonName: addon}
		}
		return a
	}
	for name, tc := range map[string]struct {
		apps []v1beta1.Application
		want []string
	}{
		"none": {},
		"leaves out what an addon renders": {
			apps: []v1beta1.Application{app("addon-fluxcd", "fluxcd"), app("crate-fluxcd", "fluxcd"), app("fluxcd-extra", "fluxcd")},
			want: []string{"addon-fluxcd"},
		},
		"leaves out a crate whose addon is gone": {
			apps: []v1beta1.Application{app("crate-fluxcd", "fluxcd")},
		},
		"keeps an addon KubeVela 1.1 installed": {
			apps: []v1beta1.Application{app("crate-fluxcd", "fluxcd"), app("fluxcd", "fluxcd")},
			want: []string{"fluxcd"},
		},
		"prefers the current name, whatever the order": {
			apps: []v1beta1.Application{app("fluxcd", "fluxcd"), app("addon-fluxcd", "fluxcd"), app("addon-velaux", "velaux")},
			want: []string{"addon-fluxcd", "addon-velaux"},
		},
		"leaves out an Application without the label": {
			apps: []v1beta1.Application{app("addon-fluxcd", ""), app("shop", "")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, a := range AddonApplications(tc.apps) {
				got = append(got, a.Name)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
