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
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rivo/tview"
	"github.com/stretchr/testify/assert"
	"k8s.io/client-go/rest"

	"github.com/oam-dev/kubevela/references/cli/top/model"
)

// uiLoop stands in for tview's event loop: queued callbacks run one at a
// time, in order, on a single goroutine.
type uiLoop struct{ updates chan func() }

func newUILoop() *uiLoop {
	l := &uiLoop{updates: make(chan func(), 100)}
	go func() {
		for f := range l.updates {
			f()
		}
	}()
	return l
}

func (l *uiLoop) queue(f func()) *tview.Application {
	l.updates <- f
	return nil
}

func TestPumpLogs_KeepsOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logC := make(chan string, 1024)
	var mu sync.Mutex
	var got []string
	go pumpLogs(ctx, logC, newUILoop().queue, func(lines []string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, lines...)
	})

	var want []string
	for i := 0; i < 3000; i++ {
		line := fmt.Sprintf("line %d\n", i)
		want = append(want, line)
		logC <- line
	}
	assert.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) == len(want)
	}, 5*time.Second, 10*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, want, got)
}

func TestPumpLogs_NoWritesAfterStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	logC := make(chan string, 1)
	var queued []func()
	done := make(chan struct{})
	go func() {
		pumpLogs(ctx, logC, func(f func()) *tview.Application {
			queued = append(queued, f)
			cancel() // the view closes before the UI runs the update
			return nil
		}, func([]string) { t.Error("wrote to a closed view") })
		close(done)
	}()
	logC <- "late line\n"
	<-done
	for _, f := range queued {
		f()
	}
	assert.Len(t, queued, 1)
}

// Opening the log view from the container view must tail that container
// only.
func TestLogView_PassesSelectedContainer(t *testing.T) {
	var gotPod, gotContainer string
	orig := printLogOfPod
	defer func() { printLogOfPod = orig }()
	printLogOfPod = func(_ context.Context, _ *rest.Config, _, _, pod, container string) (chan string, error) {
		gotPod, gotContainer = pod, container
		return make(chan string), nil
	}

	app := NewApp(nil, &rest.Config{}, "")
	ctx := context.WithValue(context.Background(), &model.CtxKeyCluster, "local")
	ctx = context.WithValue(ctx, &model.CtxKeyNamespace, "default")
	ctx = context.WithValue(ctx, &model.CtxKeyPod, "web-0")
	v := &LogView{app: app, ctx: context.WithValue(ctx, &model.CtxKeyContainer, "sidecar")}
	v.Start()
	v.cancelFunc()
	assert.Equal(t, "web-0", gotPod)
	assert.Equal(t, "sidecar", gotContainer)

	v = &LogView{app: app, ctx: ctx} // opened from the pod view
	v.Start()
	v.cancelFunc()
	assert.Equal(t, "", gotContainer)
}

// The info board is collected off the UI goroutine and applied on it:
// immediately at start, then on every tick, until the app stops.
func TestRefreshInfo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var collected int32
	applied := make(chan model.SystemInfo, 10)
	loop := newUILoop()
	done := make(chan struct{})
	go func() {
		refreshInfo(ctx, 20*time.Millisecond, func(context.Context) model.SystemInfo {
			n := atomic.AddInt32(&collected, 1)
			return model.SystemInfo{RunningApps: fmt.Sprint(n)}
		}, loop.queue, func(info model.SystemInfo) { applied <- info })
		close(done)
	}()
	select {
	case info := <-applied:
		assert.Equal(t, "1", info.RunningApps, "first collection happens right away")
	case <-time.After(time.Second):
		t.Fatal("info was not applied at start")
	}
	<-applied // and again after a tick
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("refreshInfo did not stop")
	}
}
