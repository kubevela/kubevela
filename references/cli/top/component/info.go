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
	"github.com/rivo/tview"

	"github.com/oam-dev/kubevela/references/cli/top/config"
	"github.com/oam-dev/kubevela/references/cli/top/model"
)

// InfoBoard a component which display system info
type InfoBoard struct {
	*tview.Table
	style *config.ThemeConfig
}

// NewInfo return an info component instance
func NewInfo(config *config.ThemeConfig) *InfoBoard {
	c := &InfoBoard{
		Table: tview.NewTable(),
		style: config,
	}
	return c
}

// Init lays out the info board. Values are filled in by UpdateInfo once
// they have been collected (off the UI goroutine).
func (board *InfoBoard) Init() {
	board.layout()
	board.UpdateInfo(model.SystemInfo{
		Context: loading, K8SVersion: loading, VelaCLIVersion: model.VelaCLIVersion(), VelaCoreVersion: loading,
		ClusterNum: loading, RunningApps: loading,
		VelaCore: model.ResourceRatios{CPURequest: loading, CPULimit: loading, MemRequest: loading, MemLimit: loading},
		Gateway:  model.ResourceRatios{CPURequest: loading, CPULimit: loading, MemRequest: loading, MemLimit: loading},
	})
}

// loading is shown until the first collection finishes
const loading = "..."

func (board *InfoBoard) layout() {
	titleColor := board.style.Info.Title.Color()
	row := 0
	board.SetCell(row, 0, board.sectionCell("Context").SetTextColor(titleColor))
	board.SetCell(row, 2, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 0, board.sectionCell("K8S Version").SetTextColor(titleColor))
	board.SetCell(row, 2, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 0, board.sectionCell("VelaCLI Version").SetTextColor(titleColor))
	board.SetCell(row, 2, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 0, board.sectionCell("VelaCore Version").SetTextColor(titleColor))
	board.SetCell(row, 2, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 0, board.sectionCell("Cluster Num").SetTextColor(titleColor))
	board.SetCell(row, 2, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 0, board.sectionCell("Running App Num").SetTextColor(titleColor))
	board.SetCell(row, 2, infoCell("|").SetTextColor(titleColor))

	row = 0
	board.SetCell(row, 3, infoCell("").SetTextColor(titleColor))
	board.SetCell(row, 4, infoCell("VelaCore").SetTextColor(titleColor))
	board.SetCell(row, 5, infoCell("Gateway").SetTextColor(titleColor))
	board.SetCell(row, 6, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 3, infoCell("").SetTextColor(titleColor))
	board.SetCell(row, 4, infoCell("").SetTextColor(titleColor))
	board.SetCell(row, 5, infoCell("").SetTextColor(titleColor))
	board.SetCell(row, 6, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 3, board.sectionCell("CPU Requests").SetTextColor(titleColor))
	board.SetCell(row, 6, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 3, board.sectionCell("CPU Limits").SetTextColor(titleColor))
	board.SetCell(row, 6, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 3, board.sectionCell("MEM Requests").SetTextColor(titleColor))
	board.SetCell(row, 6, infoCell("|").SetTextColor(titleColor))
	row++

	board.SetCell(row, 3, board.sectionCell("MEM Limits").SetTextColor(titleColor))
	board.SetCell(row, 6, infoCell("|").SetTextColor(titleColor))
}

// UpdateInfo renders info on the board. It touches tview state, so it must
// run on the UI goroutine (e.g. inside QueueUpdateDraw) once the app runs.
func (board *InfoBoard) UpdateInfo(info model.SystemInfo) {
	textColor := board.style.Info.Text.Color()
	for row, text := range []string{info.Context, info.K8SVersion, info.VelaCLIVersion, info.VelaCoreVersion, info.ClusterNum, info.RunningApps} {
		board.SetCell(row, 1, infoCell(text).SetTextColor(textColor))
	}
	ratios := [][2]string{
		{info.VelaCore.CPURequest, info.Gateway.CPURequest},
		{info.VelaCore.CPULimit, info.Gateway.CPULimit},
		{info.VelaCore.MemRequest, info.Gateway.MemRequest},
		{info.VelaCore.MemLimit, info.Gateway.MemLimit},
	}
	for i, r := range ratios {
		board.SetCell(i+2, 4, infoCell(r[0]).SetTextColor(textColor).SetAlign(tview.AlignCenter))
		board.SetCell(i+2, 5, infoCell(r[1]).SetTextColor(textColor).SetAlign(tview.AlignCenter))
	}
}

func (board *InfoBoard) sectionCell(t string) *tview.TableCell {
	c := tview.NewTableCell(t + ":")
	c.SetAlign(tview.AlignLeft)
	return c
}

func infoCell(t string) *tview.TableCell {
	c := tview.NewTableCell(t)
	return c
}
