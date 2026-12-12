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

// Package legacy carries the --legacy-<behaviour>=off|audit|on flags that keep an old,
// less safe behaviour available for a while after a security fix changes it.
//
//   - off enforces the new rule: the old behaviour is refused.
//   - audit keeps the old behaviour and reports each use, as a Warning Event on the object
//     concerned (when there is a recorder), a metric and a log line, so operators can find what
//     depends on it before switching to off. A use with no object of its own concerns the
//     Application its context names (WithSubject), which the controller records for every
//     reconcile.
//   - on keeps the old behaviour silently.
//
// Each flag is temporary. Call sites use Mode.Check, so the audit report cannot be forgotten.
package legacy

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/crossplane/crossplane-runtime/pkg/event"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

// Mode is the value of a --legacy-<behaviour> flag.
type Mode string

const (
	// Off enforces the new rule.
	Off Mode = "off"
	// Audit keeps the old behaviour and reports each use.
	Audit Mode = "audit"
	// On keeps the old behaviour silently.
	On Mode = "on"
)

// FlagPrefix starts every legacy flag's name.
const FlagPrefix = "legacy-"

// ReasonLegacyBehaviour is the reason of the Warning Event audit mode emits.
const ReasonLegacyBehaviour = "LegacyBehaviour"

// String implements pflag.Value.
func (m *Mode) String() string {
	if m == nil || *m == "" {
		return string(Off)
	}
	return string(*m)
}

// Set implements pflag.Value. Only off, audit and on are accepted.
func (m *Mode) Set(s string) error {
	switch v := Mode(strings.ToLower(strings.TrimSpace(s))); v {
	case Off, Audit, On:
		*m = v
		return nil
	default:
		return fmt.Errorf("must be one of off, audit or on, not %q", s)
	}
}

// Type implements pflag.Value.
func (m *Mode) Type() string { return "off|audit|on" }

// Allows reports whether the old behaviour runs: true in audit and on.
func (m Mode) Allows() bool { return m == Audit || m == On }

// Check decides one use of the old behaviour, named by flag (without the legacy- prefix) and
// described by detail. Off returns an error the caller refuses with; audit reports the use and
// returns nil; on returns nil. rec and obj may be nil.
func (m Mode) Check(ctx context.Context, rec event.Recorder, obj runtime.Object, flag, detail string) error {
	switch m {
	case Audit:
		Report(ctx, rec, obj, flag, detail)
		return nil
	case On:
		return nil
	default:
		return fmt.Errorf("%s; set --%s%s=audit or on to keep the old behaviour temporarily", detail, FlagPrefix, flag)
	}
}

// Register adds --legacy-<name> to fs, bound to target with the default def. behaviour is the
// first sentence of the help: what the flag keeps. extraHelp is appended after the uniform text.
func Register(fs *pflag.FlagSet, name string, target *Mode, def Mode, behaviour string, extraHelp ...string) {
	*target = def
	help := []string{strings.TrimSpace(behaviour),
		"off enforces the new rule; audit keeps the old behaviour and reports each use as a metric " +
			"(kubevela_legacy_behaviour_total), a log line naming the object that relies on it (the Application, for a use in its render, " +
			"workflow or dispatch) and, from the controller, a Warning Event on that object (Application admission only logs: the Application may not exist yet); " +
			"on keeps the old behaviour silently.",
		"Temporary: this flag will be removed in a later release."}
	for _, h := range extraHelp {
		if h = strings.TrimSpace(h); h != "" {
			help = append(help, h)
		}
	}
	fs.Var(target, FlagPrefix+name, strings.Join(help, " "))
}

// Uses counts each use of an old behaviour that audit mode let through, by flag.
var Uses = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "kubevela_legacy_behaviour_total",
	Help: "Uses of an old behaviour kept by a --legacy-<behaviour>=audit flag, by flag.",
}, []string{"flag"})

func init() {
	metrics.Registry.MustRegister(Uses)
}

// logEvery is how often one use is logged again for the same object (or detail) and flag.
const logEvery = time.Hour

var (
	logMu   sync.Mutex
	lastLog = map[string]time.Time{}
	now     = time.Now
)

type subjectKey struct{}

type subject struct {
	rec event.Recorder
	obj runtime.Object
}

// WithSubject records in ctx the object every audited use under ctx concerns, and the recorder
// its Warning Event goes through. The controller records the Application it reconciles, so a use
// deep in a render, a workflow step or dispatch, whose caller has no object to pass, still names
// the Application that relies on the old behaviour. rec may be nil: the log line then names obj,
// and no Event is emitted unless the caller of Check or Report passes a recorder, which is then
// used with obj. An object passed to Check or Report wins over the one recorded here.
func WithSubject(ctx context.Context, rec event.Recorder, obj runtime.Object) context.Context {
	if ctx == nil || obj == nil {
		return ctx
	}
	return context.WithValue(ctx, subjectKey{}, subject{rec: rec, obj: obj})
}

// WithSubjectOf records in ctx the subject from records, if any. It is for a check that runs
// under a context of its own (one that must not carry from's cluster or deadline) yet reports
// on the same object.
func WithSubjectOf(ctx, from context.Context) context.Context {
	rec, obj := subjectFrom(from)
	return WithSubject(ctx, rec, obj)
}

// subjectFrom returns the subject recorded in ctx, if any.
func subjectFrom(ctx context.Context) (event.Recorder, runtime.Object) {
	if ctx == nil {
		return nil, nil
	}
	s, _ := ctx.Value(subjectKey{}).(subject)
	return s.rec, s.obj
}

// Report records one audited use of the old behaviour behind flag: a Warning Event on obj when
// rec and obj are both set, the metric, and a log line at most once an hour per object (or,
// without one, per detail) and flag. Without obj, the subject ctx records (WithSubject) is used,
// with its recorder unless rec is set, and its log line is throttled per subject and detail, since one Application's render may rely
// on the old behaviour in several places.
func Report(ctx context.Context, rec event.Recorder, obj runtime.Object, flag, detail string) {
	Uses.WithLabelValues(flag).Inc()
	message := fmt.Sprintf("%s (allowed by --%s%s=audit)", detail, FlagPrefix, flag)
	fromCtx := false
	if obj == nil {
		ctxRec, ctxObj := subjectFrom(ctx)
		obj, fromCtx = ctxObj, ctxObj != nil
		if rec == nil {
			rec = ctxRec
		}
	}
	if rec != nil && obj != nil {
		rec.Event(obj, event.Warning(ReasonLegacyBehaviour, fmt.Errorf("%s", message)))
	}
	key := flag + "\x00" + objectKey(obj, detail)
	if fromCtx {
		key += "\x00" + detail
	}
	logMu.Lock()
	t := now()
	last, seen := lastLog[key]
	if !seen || t.Sub(last) >= logEvery {
		lastLog[key] = t
		if len(lastLog) > 10000 {
			for k, v := range lastLog {
				if t.Sub(v) >= logEvery {
					delete(lastLog, k)
				}
			}
			// Still full of recent keys (many distinct objects in audit mode): start
			// over rather than walk the whole map on every report. While more than
			// 10000 objects report within the hour, the reset keeps clearing their
			// keys, so a repeat may be logged every time; the Event and metric are
			// unaffected.
			if len(lastLog) > 10000 {
				lastLog = map[string]time.Time{key: t}
			}
		}
		seen = false
	}
	logMu.Unlock()
	if !seen {
		klog.InfoS("Legacy behaviour used", "flag", FlagPrefix+flag, "object", objectKey(obj, ""), "detail", detail)
	}
}

// objectKey names obj for the log throttle, or falls back to detail. The name
// carries the group as well as the Kind, so two kinds that share a Kind name in
// different groups are throttled apart.
func objectKey(obj runtime.Object, fallback string) string {
	if obj == nil {
		return fallback
	}
	acc, err := meta.Accessor(obj)
	if err != nil {
		return fallback
	}
	kind := obj.GetObjectKind().GroupVersionKind().GroupKind().String()
	if kind == "" {
		kind = fmt.Sprintf("%T", obj)
	}
	return kind + "/" + acc.GetNamespace() + "/" + acc.GetName()
}
