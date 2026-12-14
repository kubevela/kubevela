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

package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/oam-dev/kubevela/pkg/multicluster"
	querytypes "github.com/oam-dev/kubevela/pkg/utils/types"
)

const (
	// defaultTailLines is what get_logs returns per pod when unspecified.
	defaultTailLines int64 = 200
	// maxTailLines caps a request so a single call cannot flood a context
	// window. Larger windows belong in the observability MCP.
	maxTailLines int64 = 2000
	// maxLogBytesPerPod bounds the bytes read per pod regardless of lines.
	maxLogBytesPerPod = 256 << 10
	// maxLogPods bounds how many pods one call tails when none is named.
	maxLogPods = 5
	podKind    = "Pod"
)

// errLogStreamCapped reports that a log stream reached maxLogStreamBytes and
// was not read to its end.
var errLogStreamCapped = errors.New("log stream exceeded the read cap")

// maxLogStreamBytes caps the bytes read from one log stream. tailLines
// bounds the lines the API server returns but not their length, so without
// this cap a stream of very long lines would be read in full. It is a
// variable so tests can lower it.
var maxLogStreamBytes = 16 * maxLogBytesPerPod

// PodLogsFunc opens a log stream for one pod. Options.PodLogs lets tests
// supply one without an API server.
type PodLogsFunc func(ctx context.Context, cfg *rest.Config, cluster, namespace, pod string, opts *corev1.PodLogOptions) (io.ReadCloser, error)

// GetLogsInput selects pods of an Application and how much to read.
type GetLogsInput struct {
	ApplicationRef
	Component    string `json:"component,omitempty" jsonschema:"Only pods of this component."`
	Cluster      string `json:"cluster,omitempty" jsonschema:"Only pods in this cluster. Use local for the control plane."`
	Pod          string `json:"pod,omitempty" jsonschema:"One pod by name. Empty tails up to five pods."`
	Container    string `json:"container,omitempty" jsonschema:"Container name. Empty uses the first container and lists the others."`
	TailLines    int64  `json:"tailLines,omitempty" jsonschema:"Lines per pod from the end. Default 200, maximum 2000."`
	SinceSeconds int64  `json:"sinceSeconds,omitempty" jsonschema:"Only lines newer than this many seconds."`
	Previous     bool   `json:"previous,omitempty" jsonschema:"Read the previous container instance, for crash loops."`
}

// PodLogs is the tail of one container in one pod.
type PodLogs struct {
	Cluster    string   `json:"cluster"`
	Namespace  string   `json:"namespace"`
	Pod        string   `json:"pod"`
	Component  string   `json:"component,omitempty"`
	Container  string   `json:"container"`
	Containers []string `json:"containers,omitempty"`
	Phase      string   `json:"phase,omitempty"`
	Lines      []string `json:"lines"`
	Truncated  bool     `json:"truncated"`
	Note       string   `json:"note,omitempty" jsonschema:"Set when reading stopped at the per-stream byte cap: the lines shown are the newest of what was read, and lines written after the cap were not read."`
	Error      string   `json:"error,omitempty"`
}

// GetLogsOutput is the structured result of get_logs.
type GetLogsOutput struct {
	Application string    `json:"application"`
	Namespace   string    `json:"namespace"`
	Pods        []PodLogs `json:"pods" jsonschema:"One entry per pod read, with its lines and whether they were cut."`
	// Handles carry on to an observability server for logs older than the
	// tail, or for metrics and traces of the same pods.
	Handles  Handles  `json:"handles" jsonschema:"Exact identifiers for the pods this call selected, their labels and the time window, for an observability server that holds older logs, metrics and traces. Use them verbatim."`
	Evidence []string `json:"evidence"`
	Meta     Meta     `json:"meta"`
}

// podTarget is a pod found in the resource tree.
type podTarget struct {
	cluster, namespace, name, component, phase string
	containers                                 []string
}

func (d *deps) getLogs(ctx context.Context, _ *sdk.CallToolRequest, in GetLogsInput) (*sdk.CallToolResult, GetLogsOutput, error) {
	out := GetLogsOutput{Pods: []PodLogs{}}
	app, err := d.loadApplication(ctx, in.ApplicationRef)
	if err != nil {
		return nil, out, err
	}
	out.Application, out.Namespace = app.Name, app.Namespace
	out.Evidence = []string{applicationEvidence(app)}

	applied, info, err := d.listAppliedResources(ctx, app, in.Component, in.Cluster)
	if err != nil {
		return nil, out, err
	}
	targets := collectPods(applied)
	if in.Pod != "" {
		targets = selectPod(targets, in.Pod)
		switch {
		case len(targets) == 0 && (len(info.unread) > 0 || len(info.untraced) > 0 || info.withheld > 0):
			return nil, out, fmt.Errorf("pod %q was not found under the resources of application %s/%s whose trees were read; it may belong to a recorded resource whose tree was not read: %s", in.Pod, app.Namespace, app.Name, strings.Join(incompleteInventory(info), "; "))
		case len(targets) == 0:
			return nil, out, fmt.Errorf("pod %q is not managed by application %s/%s", in.Pod, app.Namespace, app.Name)
		case len(targets) > 1:
			where := make([]string, 0, len(targets))
			for _, t := range targets {
				where = append(where, t.cluster+"/"+t.namespace)
			}
			return nil, out, fmt.Errorf("pod %q exists in %s; name the cluster to choose one", in.Pod, strings.Join(where, ", "))
		}
	}
	if len(targets) == 0 {
		if incomplete := incompleteInventory(info); len(incomplete) > 0 {
			return nil, out, fmt.Errorf("no pods matching the filter were found under the resources of application %s/%s whose trees were read; they may belong to a recorded resource whose tree was not read: %s", app.Namespace, app.Name, strings.Join(incomplete, "; "))
		}
		return nil, out, fmt.Errorf("application %s/%s has no pods matching the filter", app.Namespace, app.Name)
	}
	meta := d.meta(ctx)
	meta.Warnings = append(meta.Warnings, withheldWarning(info.withheld)...)
	meta.Warnings = append(meta.Warnings, info.notes...)
	if len(info.untraced) > 0 {
		meta.Truncated = true
	}
	clusters := map[string]bool{}
	for _, t := range targets {
		clusters[t.cluster] = true
	}
	if w := d.remoteReadWarning(ctx, clusters); w != "" {
		meta.Warnings = append(meta.Warnings, w)
	}
	if len(targets) > maxLogPods {
		meta.Warnings = append(meta.Warnings, fmt.Sprintf("%d pods matched; only the first %d were read, name a pod to read another", len(targets), maxLogPods))
		meta.Truncated = true
		targets = targets[:maxLogPods]
	}
	opts := logOptions(in)
	if in.TailLines > maxTailLines {
		meta.Warnings = append(meta.Warnings, fmt.Sprintf("tailLines %d is above the maximum; %d lines per pod were read", in.TailLines, maxTailLines))
		meta.Truncated = true
	}
	for _, t := range targets {
		pl := d.readPodLogs(ctx, t, in.Container, opts)
		if pl.Truncated {
			meta.Truncated = true
		}
		out.Pods = append(out.Pods, pl)
		out.Evidence = append(out.Evidence, fmt.Sprintf("Pod %s/%s container %s in cluster %s", t.namespace, t.name, pl.Container, t.cluster))
	}
	// The handles' pod-cap note is dropped: the pods below replace the
	// handle list, and the per-call cap above already says what was cut.
	handles, handleEvidence, handleUnknowns, _ := d.buildHandles(ctx, d.f.Client(), app, applied, time.Now().UTC())
	// The handles describe the pods this call read, after the pod filter and
	// the per-call cap, not every pod the Application runs.
	handles.Pods = make([]PodHandle, 0, len(targets))
	read := map[string]bool{}
	for _, t := range targets {
		handles.Pods = append(handles.Pods, PodHandle{Cluster: t.cluster, Namespace: t.namespace, Name: t.name, Component: t.component})
		read[t.cluster] = true
	}
	handles.Clusters = sortedKeys(read)
	out.Handles = handles
	out.Evidence = append(out.Evidence, handleEvidence...)
	meta.Warnings = append(meta.Warnings, handleUnknowns...)
	out.Meta = meta
	return nil, out, nil
}

// incompleteInventory says which recorded resources had no tree read, by
// reason, so an answer about a missing pod does not claim it is unmanaged.
func incompleteInventory(info appliedInfo) []string {
	var parts []string
	if n := len(info.untraced); n > 0 {
		parts = append(parts, fmt.Sprintf("%d resources were not traced because the Application spans more cluster and namespace pairs than this server traces; narrow the request by component or cluster to trace them", n))
	}
	if info.withheld > 0 {
		parts = append(parts, fmt.Sprintf("%d resources are outside this server's allowed namespaces and were withheld", info.withheld))
	}
	if len(info.unread) > 0 {
		parts = append(parts, unreadList(info.unread))
	}
	return parts
}

// unreadList names recorded resources the tree pass could not read, for an
// error that must not claim their pods do not exist.
func unreadList(unread []querytypes.AppliedResource) string {
	names := make([]string, 0, len(unread))
	for _, r := range unread {
		names = append(names, r.Kind+" "+objectName(r.Namespace, r.Name)+" in cluster "+clusterName(r.Cluster))
	}
	sort.Strings(names)
	more := ""
	if len(names) > maxUnreadListed {
		names, more = names[:maxUnreadListed], fmt.Sprintf(" and %d more", len(names)-maxUnreadListed)
	}
	return fmt.Sprintf("%d recorded resources that could not be read, or were deleted after they were recorded: %s%s", len(unread), strings.Join(names, ", "), more)
}

func logOptions(in GetLogsInput) corev1.PodLogOptions {
	tail := in.TailLines
	if tail <= 0 {
		tail = defaultTailLines
	}
	if tail > maxTailLines {
		tail = maxTailLines
	}
	opts := corev1.PodLogOptions{TailLines: &tail, Previous: in.Previous}
	if in.SinceSeconds > 0 {
		since := in.SinceSeconds
		opts.SinceSeconds = &since
	}
	return opts
}

// readPodLogs streams one container's tail under the byte budget and
// redacts each line.
func (d *deps) readPodLogs(ctx context.Context, t podTarget, container string, opts corev1.PodLogOptions) PodLogs {
	pl := PodLogs{
		Cluster:    t.cluster,
		Namespace:  t.namespace,
		Pod:        t.name,
		Component:  t.component,
		Containers: t.containers,
		Phase:      t.phase,
		Lines:      []string{},
	}
	switch {
	case container != "":
		pl.Container = container
	case len(t.containers) > 0:
		pl.Container = t.containers[0]
	}
	opts.Container = pl.Container
	rc, err := d.opts.PodLogs(ctx, d.f.Config(), t.cluster, t.namespace, t.name, &opts)
	if err != nil {
		pl.Error = redactLine(err.Error())
		return pl
	}
	defer func() { _ = rc.Close() }()
	pl.Lines, pl.Truncated, err = readLines(rc, maxLogBytesPerPod)
	switch {
	case errors.Is(err, errLogStreamCapped):
		pl.Note = fmt.Sprintf("the log stream exceeded the %d byte read cap, so reading stopped there; the lines shown are the newest of what was read, and newer lines beyond the cap were not read. Lower tailLines or set sinceSeconds to reach them", maxLogStreamBytes)
	case err != nil:
		pl.Error = redactLine(err.Error())
	}
	return pl
}

// readLines reads newline-separated text and keeps at most the last budget
// bytes of it, redacting each line. The API server has already selected the
// requested tail, and its newest lines usually explain a failure, so the
// budget drops the oldest bytes. Truncated is set only when the stream had
// more than the budget; a line cut by the budget is dropped rather than
// returned partial.
//
// At most maxLogStreamBytes are read, plus one byte that shows whether the
// stream goes on. Only when that byte arrives is the cap reported: reading
// stops, the newest whole lines read are kept (the extra byte and any line
// it or the cap cut are dropped), Truncated is set, and the error is
// errLogStreamCapped. A stream exactly at the cap is read to its end.
func readLines(r io.Reader, budget int) ([]string, bool, error) {
	lr := &io.LimitedReader{R: r, N: int64(maxLogStreamBytes) + 1}
	data, truncated, err := readTail(lr, budget)
	capped := err == nil && lr.N == 0
	if capped {
		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			data = data[:i+1]
		} else {
			data = nil
		}
	}
	if truncated {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		} else {
			data = nil
		}
	}
	lines := []string{}
	if len(data) > 0 {
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			lines = append(lines, strings.TrimSuffix(line, "\r"))
		}
		redactKeyBlocks(lines)
		for i := range lines {
			lines[i] = redactLine(lines[i])
		}
	}
	if capped {
		truncated, err = true, errLogStreamCapped
	}
	return lines, truncated, err
}

// readTail reads r to the end and returns its last bytes, holding at most
// twice budget+1 bytes at a time. Truncated reports that the stream was
// longer than budget. In that case the result is budget+1 bytes long: its
// first byte is the one just before the budget window, so a caller that
// drops everything up to and including the first newline keeps exactly the
// whole lines that fit the budget.
func readTail(r io.Reader, budget int) ([]byte, bool, error) {
	keep := budget + 1
	chunk := min(32<<10, keep)
	// The buffer holds two windows, so the tail is moved to the front only
	// once per keep bytes read, not after every read.
	buf := make([]byte, 0, 2*keep)
	total := 0
	var err error
	for err == nil {
		if cap(buf)-len(buf) < chunk {
			buf = append(buf[:0], buf[len(buf)-keep:]...)
		}
		var n int
		n, err = r.Read(buf[len(buf) : len(buf)+chunk])
		buf = buf[:len(buf)+n]
		total += n
	}
	if len(buf) > keep {
		buf = buf[len(buf)-keep:]
	}
	if err == io.EOF {
		err = nil
	}
	return buf, total > budget, err
}

// collectPods walks every tree for Pod nodes. The collector already holds
// the live Pod object on each node, so containers and phase cost nothing.
func collectPods(applied []querytypes.AppliedResource) []podTarget {
	var pods []podTarget
	seen := map[string]bool{}
	var walk func(component string, n *querytypes.ResourceTreeNode)
	walk = func(component string, n *querytypes.ResourceTreeNode) {
		if n == nil {
			return
		}
		if n.Kind == podKind {
			key := clusterName(n.Cluster) + "/" + n.Namespace + "/" + n.Name
			if !seen[key] {
				seen[key] = true
				pods = append(pods, podTargetFromNode(component, n))
			}
		}
		for _, leaf := range n.LeafNodes {
			walk(component, leaf)
		}
	}
	for i := range applied {
		walk(applied[i].Component, applied[i].ResourceTree)
	}
	sort.SliceStable(pods, func(i, j int) bool {
		if pods[i].cluster != pods[j].cluster {
			return pods[i].cluster < pods[j].cluster
		}
		if pods[i].namespace != pods[j].namespace {
			return pods[i].namespace < pods[j].namespace
		}
		return pods[i].name < pods[j].name
	})
	return pods
}

func podTargetFromNode(component string, n *querytypes.ResourceTreeNode) podTarget {
	t := podTarget{cluster: clusterName(n.Cluster), namespace: n.Namespace, name: n.Name, component: component}
	if n.Object != nil {
		t.containers = containerNames(n.Object)
		t.phase, _, _ = unstructured.NestedString(n.Object.Object, "status", "phase")
	}
	return t
}

func containerNames(obj *unstructured.Unstructured) []string {
	var names []string
	// Regular containers first, so the default is the workload, not setup.
	for _, field := range []string{"containers", "initContainers"} {
		items, _, _ := unstructured.NestedSlice(obj.Object, "spec", field)
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				if name, ok := m["name"].(string); ok && name != "" {
					names = append(names, name)
				}
			}
		}
	}
	return names
}

// selectPod returns every target with the name; more than one means the
// same pod name exists in several clusters or namespaces.
func selectPod(targets []podTarget, name string) []podTarget {
	var out []podTarget
	for _, t := range targets {
		if t.name == name {
			out = append(out, t)
		}
	}
	return out
}

// streamPodLogs is the default PodLogsFunc: a clientset on the factory's
// config, which already carries the multicluster transport, reading the
// pod's log subresource in its cluster.
func (d *deps) streamPodLogs(ctx context.Context, cfg *rest.Config, cluster, namespace, pod string, opts *corev1.PodLogOptions) (io.ReadCloser, error) {
	if cfg == nil {
		return nil, errNoConfig
	}
	cs, err := d.clientset(cfg)
	if err != nil {
		return nil, err
	}
	if cluster != "" && cluster != localCluster {
		ctx = multicluster.ContextWithClusterName(ctx, cluster)
	}
	return cs.CoreV1().Pods(namespace).GetLogs(pod, opts).Stream(ctx)
}

func (d *deps) clientset(cfg *rest.Config) (kubernetes.Interface, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cs != nil {
		return d.cs, nil
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes clientset: %w", err)
	}
	d.cs = cs
	return cs, nil
}

var (
	pemKeyBegin = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----`)
	pemKeyEnd   = regexp.MustCompile(`-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----`)
	// pemBodyLine is a line of a PEM body: base64 only, as a key printed on
	// its own would be.
	pemBodyLine = regexp.MustCompile(`^\s*[A-Za-z0-9+/=]{16,}\s*$`)
	// pemLastBodyLine is the last line of a PEM body, which is as short as
	// the key's remainder: four base64 characters or more.
	pemLastBodyLine = regexp.MustCompile(`^\s*[A-Za-z0-9+/=]{4,}\s*$`)
	// pemBodyTail is a full line of key body at the end of a line inside a
	// key, after any prefix a logger writes; a blank line or an armor header
	// (Version: 1) is part of the key too.
	pemBodyTail  = regexp.MustCompile(`(?:^|\s)([A-Za-z0-9+/=]{16,})\s*$`)
	pemKeyHeader = regexp.MustCompile(`^\s*$|^\s*[A-Za-z][A-Za-z-]*: `)
)

// redactKeyBlocks replaces the lines of PEM private keys in a log tail,
// which line-by-line redaction cannot see: the PEM pattern needs the BEGIN
// line, the body and the END line in one string. Every line from a BEGIN
// line to its END line is replaced; the BEGIN and END lines keep their
// markers so a reader can tell a key was there, and body on the BEGIN line
// is replaced too. Every line between them is replaced whatever it holds,
// since a logger may wrap each body line in its own prefix or suffix. When
// the END line was not returned, the key ends at the first line that is
// neither key body nor an armor header. When the tail starts inside a key,
// the base64 lines just above the first END line are replaced too.
func redactKeyBlocks(lines []string) {
	// inBody is set from a key's first body line: armor headers come
	// before it.
	inKey, inBody := false, false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		switch {
		case !inKey && pemKeyBegin.MatchString(line):
			inKey, inBody = !pemKeyEnd.MatchString(line), false
			if !inKey {
				continue
			}
			loc := pemKeyBegin.FindStringIndex(line)
			if loc[1] < len(line) {
				lines[i] = line[:loc[1]] + redactedValue
			}
			if end := keyEndAfter(lines, i); end > 0 {
				for j := i + 1; j < end; j++ {
					lines[j] = redactedValue
				}
				i, inKey = end, false
			}
		case inKey && pemKeyEnd.MatchString(line):
			inKey = false
		case inKey && !inBody && pemKeyHeader.MatchString(line):
			lines[i] = redactedValue
		case inKey && pemBodyTail.MatchString(line):
			loc := pemBodyTail.FindStringSubmatchIndex(line)
			lines[i], inBody = line[:loc[2]]+redactedValue, true
		case inKey && pemLastBodyLine.MatchString(line) && i+1 < len(lines) && pemKeyEnd.MatchString(lines[i+1]):
			// the body's last line, or an armor checksum, can be short
			lines[i] = redactedValue
		case inKey:
			inKey = false
		case pemKeyEnd.MatchString(line):
			// the BEGIN line fell outside the tail. The line just above END
			// is the body's last, which may be short; the lines above it
			// are full ones.
			j := i - 1
			if j >= 0 && pemLastBodyLine.MatchString(lines[j]) {
				lines[j] = redactedValue
				j--
			}
			for ; j >= 0 && pemBodyLine.MatchString(lines[j]); j-- {
				lines[j] = redactedValue
			}
		}
	}
}

// keyEndAfter is the index of the first END line after lines[begin], or 0
// when there is none before the next BEGIN line or the end of the tail.
func keyEndAfter(lines []string, begin int) int {
	for j := begin + 1; j < len(lines); j++ {
		switch {
		case pemKeyEnd.MatchString(lines[j]):
			return j
		case pemKeyBegin.MatchString(lines[j]):
			return 0
		}
	}
	return 0
}
