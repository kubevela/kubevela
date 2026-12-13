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

package legacy

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/pkg/event"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
)

type recorder struct{ events []event.Event }

func (r *recorder) Event(_ runtime.Object, e event.Event)    { r.events = append(r.events, e) }
func (r *recorder) WithAnnotations(...string) event.Recorder { return r }

func TestRegisterParsesOnlyTheThreeModes(t *testing.T) {
	var m Mode
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	Register(fs, "cluster-scoped-writes", &m, Off, "Lets Applications outside vela-system write cluster-scoped objects.",
		"Not recommended.")
	require.Equal(t, Off, m, "the default is applied")

	f := fs.Lookup("legacy-cluster-scoped-writes")
	require.NotNil(t, f)
	require.Equal(t, "off|audit|on", f.Value.Type())
	require.True(t, strings.HasPrefix(f.Usage, "Lets Applications outside vela-system write cluster-scoped objects. off enforces"), f.Usage)
	require.True(t, strings.HasSuffix(f.Usage, "Not recommended."), f.Usage)
	require.Contains(t, f.Usage, "reports each use as a metric (kubevela_legacy_behaviour_total), a log line naming the object "+
		"that relies on it (the Application, for a use in its render, workflow or dispatch) and, from the controller, a Warning Event on that object "+
		"(Application admission only logs: the Application may not exist yet);")

	for in, want := range map[string]Mode{"audit": Audit, "ON": On, " off ": Off} {
		require.NoError(t, fs.Parse([]string{"--legacy-cluster-scoped-writes=" + in}))
		require.Equal(t, want, m)
	}
	require.Error(t, fs.Parse([]string{"--legacy-cluster-scoped-writes=true"}))
	require.Error(t, fs.Parse([]string{"--legacy-cluster-scoped-writes="}))
}

func TestAllows(t *testing.T) {
	require.False(t, Off.Allows())
	require.True(t, Audit.Allows())
	require.True(t, On.Allows())
	require.False(t, Mode("").Allows(), "an unset mode enforces the new rule")
}

func TestCheck(t *testing.T) {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "team-a"}}
	ctx := context.Background()

	err := Off.Check(ctx, nil, cm, "ref-objects-cluster-scoped", "ref-objects may not select cluster-scoped ResourceTracker")
	require.EqualError(t, err, "ref-objects may not select cluster-scoped ResourceTracker; set --legacy-ref-objects-cluster-scoped=audit or on to keep the old behaviour temporarily")
	require.Error(t, Mode("").Check(ctx, nil, nil, "f", "d"), "unset is off")

	before := testutil.ToFloat64(Uses.WithLabelValues("ref-objects-cluster-scoped"))
	rec := &recorder{}
	require.NoError(t, Audit.Check(ctx, rec, cm, "ref-objects-cluster-scoped", "selected ResourceTracker"))
	require.Len(t, rec.events, 1)
	require.Equal(t, event.TypeWarning, rec.events[0].Type)
	require.Equal(t, event.Reason(ReasonLegacyBehaviour), rec.events[0].Reason)
	require.Contains(t, rec.events[0].Message, "--legacy-ref-objects-cluster-scoped=audit")
	require.Equal(t, before+1, testutil.ToFloat64(Uses.WithLabelValues("ref-objects-cluster-scoped")))

	require.NoError(t, Audit.Check(ctx, nil, nil, "workload-read-providers", "kube.#Get during render"), "no recorder, no object")

	rec = &recorder{}
	require.NoError(t, On.Check(ctx, rec, cm, "ref-objects-cluster-scoped", "selected ResourceTracker"))
	require.Empty(t, rec.events, "on is silent")
}

func TestReportLogsOncePerHourPerObject(t *testing.T) {
	logMu.Lock()
	lastLog = map[string]time.Time{}
	logMu.Unlock()
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	clock := t0
	now = func() time.Time { return clock }
	defer func() { now = time.Now }()

	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "team-a"}}
	Report(context.Background(), nil, cm, "f", "first")
	Report(context.Background(), nil, cm, "f", "second")
	require.Equal(t, t0, lastLog["f\x00*v1.ConfigMap/team-a/x"], "the second use within the hour is not logged again")
	clock = t0.Add(time.Hour)
	Report(context.Background(), nil, cm, "f", "third")
	require.Equal(t, clock, lastLog["f\x00*v1.ConfigMap/team-a/x"])

	Report(context.Background(), nil, nil, "f", "no object")
	_, ok := lastLog["f\x00no object"]
	require.True(t, ok, "without an object the detail is the key")
}

// When the throttle map is still over its bound after the sweep (many distinct
// objects within the hour), it starts over instead of growing without limit.
func TestReportBoundsTheLogThrottle(t *testing.T) {
	logMu.Lock()
	lastLog = map[string]time.Time{}
	logMu.Unlock()
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	now = func() time.Time { return t0 }
	defer func() { now = time.Now }()

	for i := 0; i <= 10000; i++ {
		Report(context.Background(), nil, nil, "f", "use "+strconv.Itoa(i))
	}
	logMu.Lock()
	defer logMu.Unlock()
	require.Len(t, lastLog, 1, "the map starts over with the latest key")
	_, ok := lastLog["f\x00use 10000"]
	require.True(t, ok)
}

// The log throttle names an object by group, kind, namespace and name, so two
// kinds that share a Kind name in different groups are throttled apart.
func TestObjectKeyIncludesGroup(t *testing.T) {
	obj := func(group string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(schema.GroupVersionKind{Group: group, Version: "v1", Kind: "Certificate"})
		u.SetNamespace("team-a")
		u.SetName("web")
		return u
	}
	a, b := objectKey(obj("cert-manager.io"), ""), objectKey(obj("example.com"), "")
	require.NotEqual(t, a, b)
	require.Equal(t, "Certificate.cert-manager.io/team-a/web", a)
	require.Equal(t, "Certificate/team-a/web", objectKey(obj(""), ""), "the core group adds nothing")
	require.NotEqual(t, objectKey(obj("cert-manager.io"), ""), func() string {
		o := obj("cert-manager.io")
		o.SetNamespace("team-b")
		return objectKey(o, "")
	}(), "namespace is part of the key")
}

// When the throttle map is still over its bound after dropping expired keys (many
// distinct objects reported within the hour), it starts over instead of growing and
// being walked on every report.
func TestLogThrottleStaysBounded(t *testing.T) {
	logMu.Lock()
	prevLog, prevNow := lastLog, now
	lastLog = map[string]time.Time{}
	logMu.Unlock()
	t.Cleanup(func() {
		logMu.Lock()
		lastLog, now = prevLog, prevNow
		logMu.Unlock()
	})
	at := time.Unix(1000, 0)
	now = func() time.Time { return at }
	for i := 0; i < 10005; i++ {
		Report(context.Background(), nil, nil, "bounded", "use "+strings.Repeat("x", i%7)+time.Duration(i).String())
	}
	logMu.Lock()
	n := len(lastLog)
	logMu.Unlock()
	require.LessOrEqual(t, n, 10000)
}

// An audited use whose caller passes no object names the subject its context records: the
// Event goes on it and the log line names it.
func TestReportUsesTheSubjectInContext(t *testing.T) {
	logMu.Lock()
	lastLog = map[string]time.Time{}
	logMu.Unlock()
	var buf bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&buf)
	defer func() { klog.SetOutput(io.Discard); klog.LogToStderr(true) }()

	app := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"}}
	rec := &objRecorder{}
	ctx := WithSubject(context.Background(), rec, app)

	require.NoError(t, Audit.Check(ctx, nil, nil, "cross-namespace-reads", "read team-b/cm"))
	require.NoError(t, Audit.Check(ctx, nil, nil, "cross-namespace-reads", "read team-c/cm"))
	require.Len(t, rec.objs, 2)
	require.Same(t, app, rec.objs[0])
	require.Contains(t, rec.events[1].Message, "read team-c/cm (allowed by --legacy-cross-namespace-reads=audit)")
	klog.Flush()
	require.Contains(t, buf.String(), `object="*v1.ConfigMap/team-a/app" detail="read team-b/cm"`)
	require.Contains(t, buf.String(), `detail="read team-c/cm"`, "each distinct use under one subject is logged")

	other := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "team-a"}}
	require.NoError(t, Audit.Check(ctx, nil, other, "cross-namespace-reads", "explicit"))
	require.Len(t, rec.objs, 2, "an object the caller passes wins, with the caller's recorder (none)")

	own := &objRecorder{}
	require.NoError(t, Audit.Check(ctx, own, nil, "cross-namespace-reads", "own recorder"))
	require.Len(t, rec.objs, 2, "a recorder the caller passes is kept")
	require.Len(t, own.objs, 1)
	require.Same(t, app, own.objs[0], "with the subject from the context")

	require.NoError(t, Audit.Check(WithSubject(context.Background(), nil, app), nil, nil, "cross-namespace-reads", "no recorder"))
	klog.Flush()
	require.Contains(t, buf.String(), `detail="no recorder"`)
	require.Equal(t, context.Background(), WithSubject(context.Background(), rec, nil), "no object, nothing recorded")
	var nilCtx context.Context // Report is nil-safe on purpose
	require.NotPanics(t, func() { Report(nilCtx, nil, nil, "f", "nil context") })
}

type objRecorder struct {
	objs   []runtime.Object
	events []event.Event
}

func (r *objRecorder) Event(obj runtime.Object, e event.Event) {
	r.objs = append(r.objs, obj)
	r.events = append(r.events, e)
}
func (r *objRecorder) WithAnnotations(...string) event.Recorder { return r }
