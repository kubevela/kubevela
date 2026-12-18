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

package model

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes/fake"
)

func runningPod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name:  "main",
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		}}},
	}
}

// waitForLine drains logC until a line containing want arrives.
func waitForLine(t *testing.T, logC chan string, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case line := <-logC:
			if strings.Contains(line, want) {
				return
			}
		case <-deadline:
			t.Fatalf("no log line containing %q", want)
		}
	}
}

// Leaving the log view after a tailed pod was deleted used to crash vela
// top: the removed handler called Tail.Close (closing the tail's channel)
// and cancelling the view's context closed it a second time.
func TestPodLog_PodDeletedThenViewClosed(t *testing.T) {
	cs := fake.NewSimpleClientset()
	ctx, cancel := context.WithCancel(context.Background())
	logC := make(chan string, 1024)
	pod, container := logFilters("web-0", "")
	removed := make(chan string, 1)
	tailRemoved = func(id string) { removed <- id }
	defer func() { tailRemoved = func(string) {} }()
	done := make(chan struct{})
	go func() {
		podLog(ctx, cs, "default", pod, container, labels.Everything(), logC)
		close(done)
	}()

	// give the watch a moment to be established before creating the pod
	time.Sleep(200 * time.Millisecond)
	_, err := cs.CoreV1().Pods("default").Create(ctx, runningPod("web-0"), metav1.CreateOptions{})
	require.NoError(t, err)
	// stern announces each tail it starts with "+ <pod> › <container>"
	waitForLine(t, logC, "web-0")

	require.NoError(t, cs.CoreV1().Pods("default").Delete(ctx, "web-0", metav1.DeleteOptions{}))
	select {
	case <-removed:
	case <-time.After(5 * time.Second):
		t.Fatal("the removed pod's tail was never stopped")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("podLog did not return after the context was cancelled")
	}
	// a double close panics in a background goroutine; give it time to fire
	time.Sleep(300 * time.Millisecond)
}

// The pod and container names must match exactly: "web-1" must not pull in
// the logs of "web-10" or "xweb-1".
func TestLogFilters_ExactMatch(t *testing.T) {
	pod, container := logFilters("web-1", "")
	assert.True(t, pod.MatchString("web-1"))
	assert.False(t, pod.MatchString("web-10"))
	assert.False(t, pod.MatchString("xweb-1"))
	assert.True(t, container.MatchString("anything"))

	pod, container = logFilters("a.b", "app")
	assert.False(t, pod.MatchString("axb"), "names are literal, not regexps")
	assert.True(t, container.MatchString("app"))
	assert.False(t, container.MatchString("app-sidecar"))
}
