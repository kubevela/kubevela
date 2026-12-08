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

package view

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/oam-dev/kubevela/references/cli/top/component"
	"github.com/oam-dev/kubevela/references/cli/top/model"
)

const (
	// RefreshDelay is refresh delay
	RefreshDelay = 10
	// resourceReqTimeout bounds one fetch of a view's rows (in seconds).
	// Fetches run off the UI goroutine, so a slow one only delays the
	// update; it can take as long as the refresh period.
	resourceReqTimeout = RefreshDelay
)

// tableSource is a table view that can fetch its rows. rows runs off the UI
// goroutine and must not touch tview state; BuildHeader and colorize run on
// the UI goroutine.
type tableSource interface {
	BuildHeader()
	rows(ctx context.Context) ([][]string, error)
	colorize(rowNum int)
}

// ResourceView is the interface to abstract resource view
type ResourceView interface {
	model.View
	InitView(ctx context.Context, app *App)
	Refresh(event *tcell.EventKey) *tcell.EventKey
	Update(timeoutCancel func())
	BuildHeader()
	BuildBody()
}

// ResourceViewMap is a map from resource name to resource view
var ResourceViewMap = map[string]ResourceView{
	"app":       new(ApplicationView),
	"cluster":   new(ClusterView),
	"resource":  new(ManagedResourceView),
	"ns":        new(NamespaceView),
	"cns":       new(ClusterNamespaceView),
	"pod":       new(PodView),
	"container": new(ContainerView),
}

// CommonResourceView is an abstract of resource view
type CommonResourceView struct {
	*component.Table
	app        *App
	cancelFunc func()

	// queueUpdate runs a function on the UI goroutine (tview's
	// QueueUpdateDraw, replaceable in tests)
	queueUpdate func(func()) *tview.Application
	// run is live while the view is started; fetches are tied to it
	run context.Context
	// generation identifies the latest fetch; older results are dropped
	generation uint64
	// inFlight is set while a fetch is outstanding
	inFlight atomic.Bool
}

// NewCommonView return a new common view
func NewCommonView(app *App) *CommonResourceView {
	resourceView := &CommonResourceView{
		Table:      component.NewTable(app.config.Theme),
		app:        app,
		cancelFunc: func() {},
	}
	if app.Application != nil {
		resourceView.queueUpdate = app.Application.QueueUpdateDraw
	}
	return resourceView
}

// Init the common resource view
func (v *CommonResourceView) Init() {
	v.Table.Init()
	v.SetBorder(true)
	v.SetTitleColor(v.app.config.Theme.Table.Title.Color())
	v.SetSelectable(true, false)
	v.bindKeys()
	v.app.SetFocus(v)
}

// Name return the name of common view
func (v *CommonResourceView) Name() string {
	return "Resource"
}

// BuildHeader render the header of table
func (v *CommonResourceView) BuildHeader(header []string) {
	for i := 0; i < len(header); i++ {
		c := tview.NewTableCell(header[i])
		c.SetTextColor(v.app.config.Theme.Table.Header.Color())
		c.SetExpansion(3)
		v.SetCell(0, i, c)
	}
}

// BuildBody render the body of table
func (v *CommonResourceView) BuildBody(body [][]string) {
	rowNum := len(body)
	for i := 0; i < rowNum; i++ {
		columnNum := len(body[i])
		for j := 0; j < columnNum; j++ {
			c := tview.NewTableCell(body[i][j])
			c.SetTextColor(v.app.config.Theme.Table.Body.Color())
			c.SetExpansion(3)
			v.SetCell(i+1, j, c)
		}
	}
}

// Stop the refresh goroutine and clear the table content
func (v *CommonResourceView) Stop() {
	v.Table.Stop()
	v.cancelFunc()
	v.cancelFunc = func() {}
}

// StartTable shows src's header straight away, then loads its rows in the
// background and keeps them fresh every RefreshDelay until Stop. Call it on
// the UI goroutine.
func (v *CommonResourceView) StartTable(ctx context.Context, src tableSource) {
	v.cancelFunc() // never run two loops for one (singleton) view
	run, cancel := context.WithCancel(context.Background())
	v.run, v.cancelFunc = run, cancel
	v.inFlight.Store(false)
	v.Clear()
	src.BuildHeader()
	v.Reload(ctx, src)
	go func() {
		ticker := time.NewTicker(RefreshDelay * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				if !v.inFlight.Load() {
					v.queueUpdate(func() { v.refresh(run, ctx, src) })
				}
			}
		}
	}()
}

// refresh is a refresh tick from the run that queued it. The tick may be
// handled after that run was stopped and the (singleton) view started
// again with another context, so it reloads only if its run is current.
func (v *CommonResourceView) refresh(run, ctx context.Context, src tableSource) {
	if v.run != run {
		return
	}
	v.Reload(ctx, src)
}

// Reload fetches src's rows off the UI goroutine and swaps them in on the
// UI goroutine when they arrive. Until then (and if the fetch fails) the
// table keeps its current rows. Call it on the UI goroutine.
func (v *CommonResourceView) Reload(ctx context.Context, src tableSource) {
	run := v.run
	if run == nil || run.Err() != nil {
		return
	}
	v.generation++
	gen := v.generation
	v.inFlight.Store(true)
	go func() {
		fetchCtx, cancel := context.WithTimeout(ctx, resourceReqTimeout*time.Second)
		defer cancel()
		stop := context.AfterFunc(run, cancel) // Stop abandons the fetch
		defer stop()
		rows, err := src.rows(fetchCtx)
		v.queueUpdate(func() {
			if gen != v.generation || run.Err() != nil {
				return // superseded, or the view has stopped
			}
			v.inFlight.Store(false)
			if err != nil {
				return
			}
			v.Clear()
			src.BuildHeader()
			v.BuildBody(rows)
			src.colorize(len(rows))
		})
	}()
}

// LoadNow fetches and renders src's rows synchronously, bounded by the
// request timeout. It blocks the caller and is meant for tests and
// non-interactive use; the views use StartTable and Reload.
func (v *CommonResourceView) LoadNow(ctx context.Context, src tableSource) {
	fetchCtx, cancel := context.WithTimeout(ctx, resourceReqTimeout*time.Second)
	defer cancel()
	rows, err := src.rows(fetchCtx)
	if err != nil {
		return
	}
	v.BuildBody(rows)
	src.colorize(len(rows))
}

func (v *CommonResourceView) bindKeys() {
	v.Actions().Delete([]tcell.Key{tcell.KeyESC})
	v.Actions().Add(model.KeyActions{
		component.KeyQ:    model.KeyAction{Description: "Back", Action: v.app.Back, Visible: true, Shared: true},
		component.KeyHelp: model.KeyAction{Description: "Help", Action: v.app.helpView, Visible: true, Shared: true},
		tcell.KeyCtrlT:    model.KeyAction{Description: "Switch Theme", Action: v.app.SwitchTheme, Visible: true, Shared: true},
	})
}
