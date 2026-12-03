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

package addon

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

func stepPackage() *InstallPackage {
	return &InstallPackage{Meta: Meta{Name: "x", Version: "1.0.0"}, Definitions: []ElementFile{{Name: "wait-ready.yaml", Data: `apiVersion: core.oam.dev/v1beta1
kind: WorkflowStepDefinition
metadata:
  name: wait-ready
  namespace: vela-system
spec:
  schematic:
    cue:
      template: "parameter: {}"
`}}}
}

func waitReady(t *testing.T, cli client.Client) *unstructured.Unstructured {
	t.Helper()
	d := &unstructured.Unstructured{}
	d.SetAPIVersion("core.oam.dev/v1beta1")
	d.SetKind("WorkflowStepDefinition")
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "wait-ready"}, d))
	return d
}

// A fast controller releases a definition applied ahead before the CLI
// owns it; owning it must neither conflict with nor undo the release.
func TestOwningADefinitionAppliedAheadKeepsItsRelease(t *testing.T) {
	cli := icClient(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if err := c.Create(ctx, obj, opts...); err != nil {
				return err
			}
			if _, ok := obj.(*v1beta1.Application); ok {
				d := waitReady(t, c)
				labels := d.GetLabels()
				delete(labels, oam.LabelAddonPending)
				d.SetLabels(labels)
				return c.Update(ctx, d)
			}
			return nil
		},
	})
	h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = stepPackage()
	require.NoError(t, h.dispatchAddonResource(context.Background(), h.addon))

	d := waitReady(t, cli)
	assert.NotContains(t, d.GetLabels(), oam.LabelAddonPending, "the release stands")
	require.Len(t, d.GetOwnerReferences(), 1)
	assert.Equal(t, "addon-x", d.GetOwnerReferences()[0].Name)
}

// Without a release in between, the definition stays pending and is owned.
func TestADefinitionAppliedAheadStaysPendingUntilReleased(t *testing.T) {
	cli := icClient(interceptor.Funcs{})
	h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = stepPackage()
	require.NoError(t, h.dispatchAddonResource(context.Background(), h.addon))

	d := waitReady(t, cli)
	assert.Equal(t, "addon-x", d.GetLabels()[oam.LabelAddonPending])
	require.Len(t, d.GetOwnerReferences(), 1)
	assert.Equal(t, "addon-x", d.GetOwnerReferences()[0].Name)
}

// Enabling again leaves the definition with its one owner.
func TestReEnablingOwnsADefinitionOnce(t *testing.T) {
	cli := icClient(interceptor.Funcs{})
	for i := 0; i < 2; i++ {
		h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, nil, nil, nil)
		h.addon = stepPackage()
		require.NoError(t, h.dispatchAddonResource(context.Background(), h.addon))
	}
	assert.Len(t, waitReady(t, cli).GetOwnerReferences(), 1)
}

func pendingLeftover(app string) *unstructured.Unstructured {
	d := &unstructured.Unstructured{}
	d.SetAPIVersion("core.oam.dev/v1beta1")
	d.SetKind("WorkflowStepDefinition")
	d.SetNamespace(velatypes.DefaultKubeVelaNS)
	d.SetName("wait-ready")
	d.SetLabels(map[string]string{oam.LabelAddonPending: app})
	return d
}

func TestARefusedEnableRemovesTheDefinitionsItAppliedAhead(t *testing.T) {
	cli := icClient(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*v1beta1.Application); ok {
				return errors.New("admission webhook refused it")
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = stepPackage()
	err := h.dispatchAddonResource(context.Background(), h.addon)
	require.ErrorContains(t, err, "admission webhook refused it")
	d := &unstructured.Unstructured{}
	d.SetAPIVersion("core.oam.dev/v1beta1")
	d.SetKind("WorkflowStepDefinition")
	err = cli.Get(context.Background(), client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "wait-ready"}, d)
	assert.True(t, apierrors.IsNotFound(err), "nothing is left behind to block a retry")
}

func TestARetryIsNotBlockedByItsOwnPendingDefinitions(t *testing.T) {
	ctx := context.Background()
	cli := icClient(interceptor.Funcs{}, pendingLeftover("addon-x"))
	conflicts, err := checkConflictDefs(ctx, cli, []*unstructured.Unstructured{pendingLeftover("addon-x")}, "addon-x")
	require.NoError(t, err)
	assert.Empty(t, conflicts)

	conflicts, err = checkConflictDefs(ctx, cli, []*unstructured.Unstructured{pendingLeftover("addon-x")}, "addon-y")
	require.NoError(t, err)
	assert.Contains(t, conflicts, "wait-ready", "another addon's pending definition still conflicts")

	h := NewAddonInstaller(ctx, cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = stepPackage()
	require.NoError(t, h.dispatchAddonResource(ctx, h.addon))
	assert.Equal(t, "addon-x", waitReady(t, cli).GetOwnerReferences()[0].Name)
}

func TestDisableRemovesPendingLeftoversWithoutAnApplication(t *testing.T) {
	ctx := context.Background()
	other := pendingLeftover("addon-y")
	other.SetName("someone-elses")
	cli := icClient(interceptor.Funcs{}, pendingLeftover("addon-x"), other)
	require.NoError(t, DisableAddon(ctx, cli, "x", nil, false))
	d := pendingLeftover("")
	assert.True(t, apierrors.IsNotFound(cli.Get(ctx, client.ObjectKeyFromObject(d), d)))
	assert.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(other), other), "another addon's leftover stays")

	err := DisableAddon(ctx, cli, "x", nil, false)
	assert.True(t, apierrors.IsNotFound(err), "with nothing to remove, an addon that is not enabled is still an error")
}

// Only step definitions go ahead of the Application, which may use them; any
// other definition may name a kind the addon's own resources serve, so it is
// applied with the Application's other outputs, still pending.
func TestOnlyStepDefinitionsAreAppliedAhead(t *testing.T) {
	var events []string
	cli := icClient(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			events = append(events, "create "+obj.GetName())
			return c.Create(ctx, obj, opts...)
		},
	})
	pkg := stepPackage()
	pkg.Definitions = append(pkg.Definitions, ElementFile{Name: "thing.yaml", Data: `apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: thing
  namespace: vela-system
spec:
  schematic:
    cue:
      template: "output: {}\nparameter: {}"
`})
	h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = pkg
	require.NoError(t, h.dispatchAddonResource(context.Background(), pkg))
	assert.Equal(t, []string{"create wait-ready", "create addon-x", "create thing"}, events)

	thing := &v1beta1.ComponentDefinition{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "thing"}, thing))
	assert.Equal(t, "addon-x", thing.Labels[oam.LabelAddonPending])
	require.Len(t, thing.OwnerReferences, 1)
}
