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

package utils

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wercker/stern/stern"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"

	querytypes "github.com/oam-dev/kubevela/pkg/utils/types"
)

const logTestTimeout = 10 * time.Second

// logServer is an API server with one pod, whose container logs "hello" and then stays open.
type logServer struct {
	*httptest.Server
	// events are the pod's watch events, sent as they arrive.
	events chan watch.EventType
	// logsClosed gets a value each time a client lets go of the log stream.
	logsClosed chan struct{}
}

func newLogServer(t *testing.T) *logServer {
	s := &logServer{events: make(chan watch.EventType, 8), logsClosed: make(chan struct{}, 8)}
	pod := &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: "main", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		}}},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			_, _ = w.Write([]byte("hello\n"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			s.logsClosed <- struct{}{}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for {
			select {
			case event := <-s.events:
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"type": event, "object": pod})
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// follow runs GetPodsLogs against the server, and returns what it returns.
func (s *logServer) follow(ctx context.Context, logC chan<- string) <-chan error {
	pod := &querytypes.PodBase{}
	pod.Metadata.Name, pod.Metadata.Namespace = "web", "default"
	done := make(chan error, 1)
	go func() {
		done <- GetPodsLogs(ctx, &rest.Config{Host: s.URL}, "", []*querytypes.PodBase{pod}, "{{.Message}}", logC, nil)
	}()
	return done
}

func receive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(logTestTimeout):
		require.FailNow(t, "timed out waiting for "+what)
		panic("unreachable")
	}
}

func requireClosed(t *testing.T, logC <-chan string) {
	t.Helper()
	require.Eventually(t, func() bool {
		select {
		case _, open := <-logC:
			return !open
		default:
			return false
		}
	}, logTestTimeout, time.Millisecond, "the channel is closed, so a reader ranging over it ends")
}

func TestGetPodsLogsStopsWithALineStillToSend(t *testing.T) {
	s := newLogServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logC := make(chan string)
	done := s.follow(ctx, logC)

	s.events <- watch.Added
	require.Contains(t, receive(t, logC, "the line naming the container"), "web")
	// Nobody reads "hello", so its sender is blocked on it when the context ends.
	time.Sleep(200 * time.Millisecond)
	cancel()

	require.NoError(t, receive(t, done, "GetPodsLogs to return"))
	requireClosed(t, logC)
	receive(t, s.logsClosed, "the log stream to be let go")
}

func TestGetPodsLogsStopsAfterAPodWasDeleted(t *testing.T) {
	s := newLogServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logC := make(chan string)
	done := s.follow(ctx, logC)

	s.events <- watch.Added
	require.Contains(t, receive(t, logC, "the line naming the container"), "web")
	require.Equal(t, "hello\n", receive(t, logC, "the container's line"))
	s.events <- watch.Deleted
	receive(t, s.logsClosed, "the deleted pod's log stream to be let go")

	// A pod of the same name is followed afresh.
	s.events <- watch.Added
	require.Contains(t, receive(t, logC, "the new pod's container"), "web")
	require.Equal(t, "hello\n", receive(t, logC, "the new container's line"))

	cancel()
	require.NoError(t, receive(t, done, "GetPodsLogs to return"))
	requireClosed(t, logC)
	receive(t, s.logsClosed, "the new pod's log stream to be let go")
	// What a tail does as its context ends happens just after GetPodsLogs returns.
	time.Sleep(200 * time.Millisecond)
}

func TestFollowTargetsEndsWithTheContextOnly(t *testing.T) {
	added, removed := make(chan *stern.Target), make(chan *stern.Target)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tails, done := make(chan context.Context, 1), make(chan struct{})
	go func() {
		defer close(done)
		followTargets(ctx, added, removed, func(ctx context.Context, _ *stern.Target) { tails <- ctx })
	}()
	added <- &stern.Target{Namespace: "default", Pod: "web", Container: "main"}
	tail := receive(t, tails, "the tail to start")

	// followTargets goes on taking from removed after added is closed, however often it finds added closed first.
	close(added)
	for i := 0; i < 100; i++ {
		select {
		case removed <- &stern.Target{Pod: "another"}:
		case <-done:
			require.FailNow(t, "followTargets returned as the watch ended")
		}
	}
	require.NoError(t, tail.Err(), "a tail outlives the watch that found its pod")

	cancel()
	receive(t, done, "followTargets to return")
	require.Error(t, tail.Err())
}
