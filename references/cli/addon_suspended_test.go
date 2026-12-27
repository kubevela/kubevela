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
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

// An addon whose workflow is suspended is reported as waiting, not as enabled.
func TestEnableReportsASuspendedWorkflow(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	for name, data := range map[string]string{
		"metadata.yaml": "name: demo\nversion: 1.0.0\ndescription: An addon.\n",
		"template.cue":  "package main\n\noutput: {\n\tapiVersion: \"core.oam.dev/v1beta1\"\n\tkind: \"Application\"\n\tspec: components: []\n}\n",
		"NOTES.cue":     "notes: \"Approve the licence before resuming.\"\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
	}
	const enabled = "Addon demo enabled successfully."
	const waiting = "Addon demo is not enabled yet: its workflow is suspended.\nTo continue: vela workflow resume addon-demo -n vela-system\n"

	for phase, want := range map[common2.ApplicationPhase]struct{ says, not string }{
		common2.ApplicationWorkflowSuspending: {says: waiting, not: enabled},
		common2.ApplicationRunning:            {says: enabled, not: "suspended"},
	} {
		t.Run(string(phase), func(t *testing.T) {
			setPhase := func(ctx context.Context, c client.Client, obj client.Object) error {
				app, ok := obj.(*v1beta1.Application)
				if !ok {
					return nil
				}
				app.Status.Phase = phase
				return c.Status().Update(ctx, app)
			}
			cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithStatusSubresource(&v1beta1.Application{}).WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if err := c.Create(ctx, obj, opts...); err != nil {
						return err
					}
					return setPhase(ctx, c, obj)
				},
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if err := c.Update(ctx, obj, opts...); err != nil {
						return err
					}
					return setPhase(ctx, c, obj)
				},
			}).Build()
			c := common.Args{}
			require.NoError(t, c.SetConfig(&rest.Config{Host: "http://127.0.0.1:1"}))
			c.SetClient(cli)
			streams := cmdutil.IOStreams{In: &bytes.Buffer{}, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}}

			// Enabled first, so that there is an addon to upgrade.
			for _, cmd := range []*cobra.Command{NewAddonEnableCommand(c, streams), NewAddonUpgradeCommand(c, streams)} {
				cmd.SetArgs([]string{dir})
				var err error
				out := icStdout(t, func() { err = cmd.Execute() })
				require.NoError(t, err, cmd.Name())
				assert.Contains(t, out, want.says, cmd.Name())
				assert.NotContains(t, out, want.not, cmd.Name())
			}

			var notes string
			_ = icStdout(t, func() {
				notes, _ = enableAddonByLocal(context.Background(), "demo", dir, cli, nil, &rest.Config{}, nil)
			})
			assert.Contains(t, notes, "Approve the licence before resuming.", "the notes come back either way")
		})
	}
}
