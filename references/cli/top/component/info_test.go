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

package component

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/oam-dev/kubevela/references/cli/top/model"
)

func TestInfo(t *testing.T) {
	info := NewInfo(&themeConfig)
	info.Init()

	assert.Equal(t, info.GetColumnCount(), 7)
	assert.Equal(t, info.GetRowCount(), 6)

	assert.Equal(t, info.GetCell(0, 0).Text, "Context:")
	assert.Equal(t, info.GetCell(1, 0).Text, "K8S Version:")
	assert.Equal(t, info.GetCell(2, 0).Text, "VelaCLI Version:")
	assert.Equal(t, info.GetCell(3, 0).Text, "VelaCore Version:")
	assert.Equal(t, info.GetCell(0, 0).Color, themeConfig.Info.Title.Color())

	// nothing is fetched by Init; values show as loading until collected
	assert.Equal(t, "...", info.GetCell(0, 1).Text)

	info.UpdateInfo(model.SystemInfo{
		Context: "kind", K8SVersion: "1.31", VelaCLIVersion: "v1", VelaCoreVersion: "v2", ClusterNum: "3", RunningApps: "2/4",
		VelaCore: model.ResourceRatios{CPURequest: "1%", CPULimit: "2%", MemRequest: "3%", MemLimit: "4%"},
		Gateway:  model.ResourceRatios{CPURequest: "5%", CPULimit: "6%", MemRequest: "7%", MemLimit: "8%"},
	})
	for row, want := range []string{"kind", "1.31", "v1", "v2", "3", "2/4"} {
		assert.Equal(t, want, info.GetCell(row, 1).Text)
	}
	// rows 2-5 are CPU Requests, CPU Limits, MEM Requests, MEM Limits
	for i, want := range [][2]string{{"1%", "5%"}, {"2%", "6%"}, {"3%", "7%"}, {"4%", "8%"}} {
		assert.Equal(t, want[0], info.GetCell(i+2, 4).Text)
		assert.Equal(t, want[1], info.GetCell(i+2, 5).Text)
	}
}
