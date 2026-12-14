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

package config

import (
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

func parseWebhookFlags(t *testing.T, args ...string) (*WebhookConfig, error) {
	t.Helper()
	c := NewWebhookConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	c.AddFlags(fs)
	return c, fs.Parse(args)
}

func restoreSubproc(t *testing.T) {
	t.Helper()
	prevEnabled := subproc.Enabled()
	prevLimits := subproc.DefaultLimits()
	prevThreshold := webhookutils.ApplicationEvalThreshold()
	prevBudget := webhookutils.ApplicationRenderBudget()
	t.Cleanup(func() {
		webhookutils.SetApplicationRenderBudget(prevBudget)
		subproc.SetEnabled(prevEnabled)
		subproc.SetDefaultLimits(prevLimits)
		webhookutils.SetApplicationEvalThreshold(prevThreshold)
	})
}

func TestAdmissionEvalDefaults(t *testing.T) {
	restoreSubproc(t)
	c, err := parseWebhookFlags(t)
	require.NoError(t, err)
	require.True(t, c.AdmissionEvalIsolation)
	require.Equal(t, subproc.DefaultMemoryBudget, c.AdmissionEvalMemory.Value())
	require.Equal(t, subproc.DefaultTimeout, c.AdmissionEvalTimeout)
	require.Equal(t, int64(webhookutils.DefaultApplicationEvalThreshold), c.AdmissionEvalApplicationThreshold.Value())

	subproc.SetEnabled(true)
	c.SyncToAdmissionEvalGlobals()
	require.True(t, subproc.Enabled())
	require.Equal(t, subproc.Limits{Memory: subproc.DefaultMemoryBudget, Timeout: subproc.DefaultTimeout}, subproc.DefaultLimits())
	require.Equal(t, webhookutils.DefaultApplicationEvalThreshold, webhookutils.ApplicationEvalThreshold())
}

// The render budget is derived from the container's limits unless set; zero derives it.
func TestAdmissionRenderBudgetFlag(t *testing.T) {
	restoreSubproc(t)
	c, err := parseWebhookFlags(t)
	require.NoError(t, err)
	require.Zero(t, c.AdmissionRenderBudget.Value(), "derived from the limits by default")

	c, err = parseWebhookFlags(t, "--admission-render-budget=1Mi")
	require.NoError(t, err)
	c.SyncToAdmissionEvalGlobals()
	require.Equal(t, int64(1<<20), webhookutils.ApplicationRenderBudget())

	c, err = parseWebhookFlags(t, "--admission-render-budget=0")
	require.NoError(t, err)
	c.SyncToAdmissionEvalGlobals()
	require.GreaterOrEqual(t, webhookutils.ApplicationRenderBudget(), int64(webhookutils.DefaultApplicationRenderBudget))
}

func TestAdmissionEvalApplicationThresholdFlag(t *testing.T) {
	restoreSubproc(t)
	c, err := parseWebhookFlags(t, "--admission-eval-application-threshold=16Ki")
	require.NoError(t, err)
	c.SyncToAdmissionEvalGlobals()
	require.Equal(t, 16<<10, webhookutils.ApplicationEvalThreshold())

	c, err = parseWebhookFlags(t, "--admission-eval-application-threshold=0")
	require.NoError(t, err, "zero sends every Application to the child")
	c.SyncToAdmissionEvalGlobals()
	require.Equal(t, 0, webhookutils.ApplicationEvalThreshold())
}

func TestAdmissionEvalFlags(t *testing.T) {
	restoreSubproc(t)
	c, err := parseWebhookFlags(t, "--admission-eval-memory=512Mi", "--admission-eval-timeout=3s")
	require.NoError(t, err)
	subproc.SetEnabled(true)
	c.SyncToAdmissionEvalGlobals()
	require.True(t, subproc.Enabled())
	require.Equal(t, subproc.Limits{Memory: 512 << 20, Timeout: 3 * time.Second}, subproc.DefaultLimits())
}

func TestAdmissionEvalIsolationOff(t *testing.T) {
	restoreSubproc(t)
	c, err := parseWebhookFlags(t, "--admission-eval-isolation=false")
	require.NoError(t, err)
	subproc.SetEnabled(true)
	c.SyncToAdmissionEvalGlobals()
	require.False(t, subproc.Enabled())
}

// Turning the flag on in a binary that is not its own child (anything but
// vela-core's main) must not enable spawning.
func TestAdmissionEvalIsolationOnDoesNotEnableALibrary(t *testing.T) {
	restoreSubproc(t)
	c, err := parseWebhookFlags(t)
	require.NoError(t, err)
	subproc.SetEnabled(false)
	c.SyncToAdmissionEvalGlobals()
	require.False(t, subproc.Enabled())
}

// The child self-test runs once the flags are applied, and only when the
// webhook is served with isolation on: otherwise no child is ever spawned, and
// a failing self-test would log that admissions "will be refused" for nothing.
func TestAdmissionEvalSelfTestFollowsTheFlags(t *testing.T) {
	restoreSubproc(t)
	prev := startSelfTest
	t.Cleanup(func() { startSelfTest = prev })
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"--use-webhook=true"}, 1},
		{[]string{"--use-webhook=true", "--admission-eval-isolation=false"}, 0},
		{[]string{"--use-webhook=false"}, 0},
	} {
		started := 0
		startSelfTest = func() { started++ }
		c, err := parseWebhookFlags(t, tc.args...)
		require.NoError(t, err)
		subproc.SetEnabled(true)
		c.SyncToAdmissionEvalGlobals()
		require.Equal(t, tc.want, started, "%v", tc.args)
	}
}

func TestAdmissionEvalRejectsBadValues(t *testing.T) {
	for _, args := range [][]string{
		{"--admission-eval-memory=lots"},
		{"--admission-eval-memory=0"},
		{"--admission-eval-memory=-1Mi"},
		{"--admission-eval-timeout=0s"},
		{"--admission-eval-timeout=-1s"},
		{"--admission-eval-application-threshold=lots"},
		{"--admission-eval-application-threshold=-1Ki"},
		{"--admission-render-budget=lots"},
		{"--admission-render-budget=-1Ki"},
		// Past the int64 the flag holds: ParseQuantity takes them, and Value() wraps them or
		// reads them as 0.
		{"--admission-eval-memory=9223372036854775808"},
		{"--admission-eval-memory=99999999999999999999999"},
		{"--admission-eval-memory=1e19"},
		{"--admission-render-budget=1e400"},
		{"--admission-eval-application-threshold=99999999999999999999999"},
	} {
		_, err := parseWebhookFlags(t, args...)
		require.Error(t, err, "%v", args)
	}
}

// Client cert verification is off unless asked for, so existing installs keep working.
func TestWebhookClientCAFileFlag(t *testing.T) {
	c, err := parseWebhookFlags(t)
	require.NoError(t, err)
	require.Empty(t, c.ClientCAFile)
	c, err = parseWebhookFlags(t, "--webhook-client-ca-file=/etc/k8s-webhook-client-ca/ca.crt")
	require.NoError(t, err)
	require.Equal(t, "/etc/k8s-webhook-client-ca/ca.crt", c.ClientCAFile)
}
