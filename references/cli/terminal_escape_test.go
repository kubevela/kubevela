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

package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"cuelang.org/go/cue"
	"github.com/fatih/color"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	commonutil "github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

// evil is what a tenant can put in a component or step name, a status message
// or a source binding: erase the line, move up a row, set the window title,
// return to the line start, 8-bit CSI, a bidi override that reorders what
// follows, and an invalid UTF-8 byte.
const evil = "x\x1b[2K\x1b[1A\x1b]0;pwned\x07\rok\u009b2J\u202e\xff"

// evilEscaped is evil as the human-readable output prints it.
const evilEscaped = `x\u001b[2K\u001b[1A\u001b]0;pwned\u0007\u000dok\u009b2J\u202e\xff`

// noColor turns the CLI's own colours off, so the output these tests check
// holds no escape sequence at all.
func noColor(t *testing.T) {
	t.Helper()
	old := color.NoColor
	color.NoColor = true
	t.Cleanup(func() { color.NoColor = old })
}

// requireInert fails when out still holds a control character a terminal acts
// on (newline and tab aside), a bidi override, or an invalid UTF-8 byte.
func requireInert(t *testing.T, out string) {
	t.Helper()
	require.True(t, utf8.ValidString(out), "invalid UTF-8 left in %q", out)
	require.NotRegexp(t, "[\x00-\x08\x0b-\x1f\x7f\u0080-\u009f\u202a-\u202e\u2066-\u2069]", out, "raw control left in %q", out)
}

func TestStatusEscapesClusterStrings(t *testing.T) {
	noColor(t)
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
			{Name: "web" + evil, Type: "webservice" + evil},
		}},
		Status: common.AppStatus{Services: []common.ApplicationComponentStatus{{
			Name: "web" + evil, Namespace: "team-a", Cluster: "c" + evil, Env: "e" + evil,
			Message: "line one\nline two" + evil,
			Details: map[string]string{"k" + evil: "v" + evil},
			Traits:  []common.ApplicationTraitStatus{{Type: "scaler" + evil, Message: "m" + evil}},
		}}},
	}
	cli := fake.NewClientBuilder().WithScheme(commonutil.Scheme).WithObjects(app).Build()
	out := &bytes.Buffer{}
	require.NoError(t, loopCheckStatus(cli, cmdutil.IOStreams{Out: out, ErrOut: out}, "shop", "team-a"))
	requireInert(t, out.String())
	// The object went through the fake client's JSON round trip, which turns
	// the invalid byte into U+FFFD, as the API server does.
	require.Contains(t, out.String(), "  - Name: web"+strings.TrimSuffix(evilEscaped, `\xff`)+"\ufffd")
	// A message keeps its own lines, indented under it so a line cannot pass
	// for another field.
	require.Contains(t, out.String(), "      Message: line one\n        line two")
}

func TestWorkflowStepStatusEscapesClusterStrings(t *testing.T) {
	noColor(t)
	out := &bytes.Buffer{}
	printWorkflowStepStatus("    ", workflowv1alpha1.StepStatus{
		ID: "id" + evil, Name: "deploy" + evil, Type: "apply" + evil,
		Phase: workflowv1alpha1.WorkflowStepPhaseSucceeded, Message: "done" + evil,
	}, cmdutil.IOStreams{Out: out, ErrOut: out}, false, nil, cue.Value{})
	requireInert(t, out.String())
	require.Contains(t, out.String(), "name: deploy"+evilEscaped)
}

// A multi-line step message cannot print lines that pass for step fields.
func TestWorkflowStepMessageContinuationsIndented(t *testing.T) {
	noColor(t)
	out := &bytes.Buffer{}
	printWorkflowStepStatus("    ", workflowv1alpha1.StepStatus{
		ID: "s1", Name: "deploy", Type: "apply", Phase: workflowv1alpha1.WorkflowStepPhaseFailed,
		Message: "boom\n  - id: s2\n    phase: succeeded",
	}, cmdutil.IOStreams{Out: out, ErrOut: out}, false, nil, cue.Value{})
	require.Contains(t, out.String(), "    message: boom\n          - id: s2\n            phase: succeeded\n")
	require.NotContains(t, out.String(), "\n  - id: s2")
}

func TestSourcesAndDependenciesEscapeClusterStrings(t *testing.T) {
	noColor(t)
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "prod"},
		Spec:       v1beta1.ApplicationSpec{Sources: []v1beta1.ApplicationSource{{Name: "registry", Type: "configmap"}}},
		Status: common.AppStatus{
			Sources: []common.ApplicationSourceStatus{{
				Name: "registry", Type: "configmap" + evil, Phase: "Failed", Message: "m" + evil,
				Resolutions: []common.SourceResolution{{StorageKey: "k" + evil, Phase: "Failed", Message: "r" + evil}},
				ConsumedBy:  []common.SourceConsumer{{DefinitionKind: "component", Name: "api" + evil, Type: "webservice"}},
			}},
			Dependencies: []common.ComponentDependency{{Component: "web" + evil, DependsOn: "db" + evil}},
			Services:     []common.ApplicationComponentStatus{{Name: "web" + evil, Message: "waiting" + evil}},
		},
	}
	var buf bytes.Buffer
	printSourcesOverview(cmdutil.IOStreams{Out: &buf, ErrOut: &buf}, app)
	requireInert(t, buf.String())

	cli := fake.NewClientBuilder().WithScheme(commonutil.Scheme).WithObjects(app).Build()
	buf.Reset()
	require.NoError(t, printAppSources(cli, "prod", "a", Filter{}, "", &buf))
	requireInert(t, buf.String())

	buf.Reset()
	require.NoError(t, printAppDependencies(cli, "prod", "a", Filter{}, "", &buf))
	requireInert(t, buf.String())
	require.Contains(t, buf.String(), `waitingx\u001b[2K`)
}

// Machine-readable output is left as it was, so it decodes to the same value.
// encoding/json escapes C0 controls such as ESC, so no cursor or erase
// sequence survives; C1 controls and DEL pass through raw.
func TestDependenciesJSONOutputUnchanged(t *testing.T) {
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "prod"},
		Status: common.AppStatus{Dependencies: []common.ComponentDependency{
			{Component: "web" + evil, DependsOn: "db"}}},
	}
	cli := fake.NewClientBuilder().WithScheme(commonutil.Scheme).WithObjects(app).Build()
	var buf bytes.Buffer
	require.NoError(t, printAppDependencies(cli, "prod", "a", Filter{}, "json", &buf))
	var got dependenciesOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	// json.Marshal turns the invalid byte into U+FFFD; nothing else changes.
	require.Equal(t, strings.ToValidUTF8("web"+evil, "\ufffd"), got.Dependencies[0].Component)
}
