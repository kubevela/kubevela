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

package view

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rivo/tview"
	"github.com/stretchr/testify/assert"
	"k8s.io/client-go/rest"
)

// fakeSource serves rows on demand: each fetch waits for a reply on next.
// A stubborn source ignores cancellation, like a call that drops its ctx.
type fakeSource struct {
	*CommonResourceView
	next     chan fetchReply
	stubborn bool
	// delivered counts results handed to the UI loop
	delivered atomic.Int32
}

type fetchReply struct {
	rows [][]string
	err  error
}

func (s *fakeSource) BuildHeader() { s.CommonResourceView.BuildHeader([]string{"Name"}) }
func (s *fakeSource) colorize(int) {}
func (s *fakeSource) rows(ctx context.Context) ([][]string, error) {
	if s.stubborn {
		r := <-s.next
		return r.rows, r.err
	}
	select {
	case r := <-s.next:
		return r.rows, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// newReloadFixture returns a source whose UI updates run on a fake UI loop.
// onUI runs a function on that loop and waits for it, so tests read the
// table the same way the UI goroutine would.
func newReloadFixture(t *testing.T) (*fakeSource, func(func())) {
	app := NewApp(nil, &rest.Config{}, "")
	loop := newUILoop()
	src := &fakeSource{CommonResourceView: NewCommonView(app), next: make(chan fetchReply)}
	src.queueUpdate = func(f func()) *tview.Application {
		src.delivered.Add(1)
		return loop.queue(f)
	}
	onUI := func(f func()) {
		done := make(chan struct{})
		loop.queue(func() { f(); close(done) })
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("UI loop is blocked")
		}
	}
	return src, onUI
}

// reply hands r to the waiting fetch, failing the test instead of hanging
// when no fetch is waiting.
func (s *fakeSource) reply(t *testing.T, r fetchReply) {
	t.Helper()
	select {
	case s.next <- r:
	case <-time.After(2 * time.Second):
		t.Fatal("no fetch is waiting for a reply")
	}
}

func (s *fakeSource) cell(onUI func(func()), row int) string {
	var text string
	onUI(func() { text = s.GetCell(row, 0).Text })
	return text
}

// Fetching must happen off the UI goroutine: while a fetch is outstanding
// the UI keeps running, and the old rows stay until new ones arrive.
func TestReload_FetchesOffTheUIGoroutine(t *testing.T) {
	src, onUI := newReloadFixture(t)
	onUI(func() { src.StartTable(context.Background(), src) })
	src.reply(t, fetchReply{rows: [][]string{{"first"}}})
	assert.Eventually(t, func() bool { return src.cell(onUI, 1) == "first" }, 2*time.Second, 10*time.Millisecond)

	// a slow refresh: the UI goroutine stays free and keeps the old rows
	onUI(func() { src.Reload(context.Background(), src) })
	assert.Equal(t, "first", src.cell(onUI, 1))
	assert.Equal(t, "Name", src.cell(onUI, 0))

	src.reply(t, fetchReply{rows: [][]string{{"second"}}})
	assert.Eventually(t, func() bool { return src.cell(onUI, 1) == "second" }, 2*time.Second, 10*time.Millisecond)
	onUI(src.Stop)
}

// A failed fetch keeps what is on screen instead of blanking the table.
func TestReload_ErrorKeepsRows(t *testing.T) {
	src, onUI := newReloadFixture(t)
	onUI(func() { src.StartTable(context.Background(), src) })
	src.reply(t, fetchReply{rows: [][]string{{"kept"}}})
	assert.Eventually(t, func() bool { return src.cell(onUI, 1) == "kept" }, 2*time.Second, 10*time.Millisecond)

	onUI(func() { src.Reload(context.Background(), src) })
	src.reply(t, fetchReply{err: errors.New("boom")})
	assert.Eventually(t, func() bool { return !src.inFlight.Load() }, 2*time.Second, 10*time.Millisecond,
		"the failed fetch must be handled")
	assert.Equal(t, "kept", src.cell(onUI, 1))
	onUI(src.Stop)
}

// Results that arrive after the view stopped must not touch the table
// (the views are singletons and may already show something else).
func TestReload_DropsResultsAfterStop(t *testing.T) {
	src, onUI := newReloadFixture(t)
	src.stubborn = true // the fetch outlives Stop and still returns rows
	onUI(func() { src.StartTable(context.Background(), src) })
	onUI(src.Stop)
	src.reply(t, fetchReply{rows: [][]string{{"stale"}}})
	assert.Eventually(t, func() bool { return src.delivered.Load() == 1 }, 2*time.Second, 10*time.Millisecond,
		"the stale result must reach the UI loop")
	// the UI loop runs in order, so the stale result has been handled by now
	assert.Equal(t, "", src.cell(onUI, 1))
}

// A refresh tick queued by an earlier run (before the singleton view was
// stopped and started again, possibly for another application) must not
// reload with that run's context.
func TestStartTable_IgnoresTicksFromAnEarlierRun(t *testing.T) {
	src, onUI := newReloadFixture(t)
	onUI(func() { src.StartTable(context.Background(), src) })
	src.reply(t, fetchReply{rows: [][]string{{"first"}}})
	var oldRun context.Context
	onUI(func() { oldRun = src.run })

	onUI(func() { src.StartTable(context.Background(), src) })
	src.reply(t, fetchReply{rows: [][]string{{"second"}}})
	assert.Eventually(t, func() bool { return src.cell(onUI, 1) == "second" }, 2*time.Second, 10*time.Millisecond)

	var before, after uint64
	onUI(func() {
		before = src.generation
		src.refresh(oldRun, context.Background(), src)
		after = src.generation
	})
	assert.Equal(t, before, after, "a tick from a stopped run must not start a fetch")
	onUI(src.Stop)
}
