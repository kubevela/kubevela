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

package model

import (
	"context"
	"regexp"
	"text/template"
	"time"

	"github.com/fatih/color"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/pkg/errors"
	"github.com/wercker/stern/stern"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/oam-dev/kubevela/pkg/multicluster"
)

// PrintLogOfPod print the log during 48h of aimed pod
func PrintLogOfPod(ctx context.Context, config *rest.Config, cluster, namespace, podName, containerName string) (chan string, error) {
	if cluster != "local" {
		ctx = multicluster.ContextWithClusterName(ctx, cluster)
	}
	pod, container := logFilters(podName, containerName)
	selector := labels.NewSelector()

	logC := make(chan string, 1024)

	// the cluster name travels in ctx; the multicluster transport wrapper
	// routes the request through the cluster gateway (on a copy, so the
	// shared config is left alone)
	config = rest.CopyConfig(config)
	config.Wrap(pkgmulticluster.NewTransportWrapper())
	clientSet, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	go podLog(ctx, clientSet, namespace, pod, container, selector, logC)

	return logC, nil
}

const (
	// logSince is how far back the log view starts
	logSince = 48 * time.Hour
	// drainQuietPeriod is how long the log channel must stay quiet before it
	// is abandoned once the view has closed
	drainQuietPeriod = time.Second
)

// logFilters returns the pod and container filters for stern. Names are
// matched literally and in full, so "web-1" does not also tail "web-10". An
// empty container name selects every container.
func logFilters(podName, containerName string) (*regexp.Regexp, *regexp.Regexp) {
	container := regexp.MustCompile(".*")
	if containerName != "" {
		container = regexp.MustCompile("^" + regexp.QuoteMeta(containerName) + "$")
	}
	return regexp.MustCompile("^" + regexp.QuoteMeta(podName) + "$"), container
}

func podLog(ctx context.Context, clientSet kubernetes.Interface, namespace string, pod, container *regexp.Regexp, selector labels.Selector, logC chan string) {
	added, removed, err := stern.Watch(ctx,
		clientSet.CoreV1().Pods(namespace),
		pod,
		container,
		nil,
		[]stern.ContainerState{stern.RUNNING, stern.TERMINATED},
		selector,
	)
	if err != nil {
		logC <- err.Error()
		return
	}

	var t string
	if color.NoColor {
		t = "{{.ContainerName}} {{.Message}}"
	} else {
		t = "{{color .ContainerColor .ContainerName}} {{.Message}}"
	}

	funs := map[string]interface{}{
		"color": func(color color.Color, text string) string {
			return color.SprintFunc()(text)
		},
	}
	template, err := template.New("log").Funcs(funs).Parse(t)
	if err != nil {
		logC <- errors.Wrap(err, "unable to parse template").Error()
		return
	}

	// The tails map is owned by this loop alone. Each tail runs under its
	// own child context, and a removed pod's tail is stopped by cancelling
	// that context. Tail.Close must not be used: it closes the same channel
	// that Tail.Start closes when its context ends (a double close panics),
	// and it writes to stderr, on top of the TUI.
	tails := make(map[string]context.CancelFunc)
	defer func() {
		for _, cancel := range tails {
			cancel()
		}
		drainLogs(logC)
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case p, ok := <-added:
			if !ok {
				return
			}
			id := p.GetID()
			if tails[id] != nil {
				continue
			}
			tail := stern.NewTail(p.Namespace, p.Pod, p.Container, template, &stern.TailOptions{
				Timestamps:   true,
				SinceSeconds: int64(logSince.Seconds()),
				Namespace:    false,
				TailLines:    nil, // default for all logs
			})
			tailCtx, cancel := context.WithCancel(ctx)
			tails[id] = cancel
			tail.Start(tailCtx, clientSet.CoreV1().Pods(p.Namespace), logC)
		case p, ok := <-removed:
			if !ok {
				return
			}
			id := p.GetID()
			if cancel := tails[id]; cancel != nil {
				cancel()
				delete(tails, id)
				tailRemoved(id)
			}
		}
	}
}

// tailRemoved is called after the tail of a removed pod was stopped (a
// test hook)
var tailRemoved = func(string) {}

// drainLogs discards lines until the channel has been quiet for a moment.
// Stern's tail goroutines block on sending to logC; once the reader has gone
// they would otherwise leak, holding their log streams open.
func drainLogs(logC chan string) {
	for {
		select {
		case <-logC:
		case <-time.After(drainQuietPeriod):
			return
		}
	}
}
