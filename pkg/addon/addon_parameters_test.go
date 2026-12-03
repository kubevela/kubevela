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
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

func installedWithPlan(t *testing.T, plan *Plan) *v1beta1.Application {
	t.Helper()
	app := installedKit("1.0.0", "")
	if plan != nil {
		require.NoError(t, RecordPlan(app, plan))
	}
	return app
}

func argsSecret(t *testing.T, args, previous map[string]any) *corev1.Secret {
	t.Helper()
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: addonutil.Addon2SecName("kit"), Namespace: velatypes.DefaultKubeVelaNS}, Data: map[string][]byte{}}
	b, err := json.Marshal(args)
	require.NoError(t, err)
	sec.Data[AddonParameterDataKey] = b
	if previous != nil {
		b, err = json.Marshal(previous)
		require.NoError(t, err)
		sec.Data[AddonPreviousParameterDataKey] = b
	}
	return sec
}

func TestPreviousAddonParameters(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name          string
		objs          func(t *testing.T) []client.Object
		args          map[string]any
		wantParams    map[string]any
		wantScenarios map[string]bool
	}{
		{"fresh install", func(*testing.T) []client.Object { return nil }, map[string]any{"mode": "b"}, nil, nil},
		{"a parameter change records the installed ones", func(t *testing.T) []client.Object {
			return []client.Object{installedWithPlan(t, &Plan{Scenarios: map[string]bool{"b": false}}), argsSecret(t, map[string]any{"mode": "a"}, nil)}
		}, map[string]any{"mode": "b"}, map[string]any{"mode": "a"}, map[string]bool{"b": false}},
		{"a re-render with the same parameters carries them forward", func(t *testing.T) []client.Object {
			return []client.Object{
				installedWithPlan(t, &Plan{Scenarios: map[string]bool{"b": true}, PreviousScenarios: map[string]bool{"b": false}}),
				argsSecret(t, map[string]any{"mode": "b"}, map[string]any{"mode": "a"}),
			}
		}, map[string]any{"mode": "b"}, map[string]any{"mode": "a"}, map[string]bool{"b": false}},
		{"the same parameters with none recorded stay absent", func(t *testing.T) []client.Object {
			return []client.Object{installedWithPlan(t, &Plan{Scenarios: map[string]bool{"b": true}}), argsSecret(t, map[string]any{"mode": "b"}, nil)}
		}, map[string]any{"mode": "b"}, nil, nil},
		{"a second change replaces them", func(t *testing.T) []client.Object {
			return []client.Object{
				installedWithPlan(t, &Plan{Scenarios: map[string]bool{"b": true}, PreviousScenarios: map[string]bool{"b": false}}),
				argsSecret(t, map[string]any{"mode": "b"}, map[string]any{"mode": "a"}),
			}
		}, map[string]any{"mode": "c"}, map[string]any{"mode": "b"}, map[string]bool{"b": true}},
		{"the scheduling recorded beside the parameters is not a parameter", func(t *testing.T) []client.Object {
			return []client.Object{installedWithPlan(t, nil), argsSecret(t, map[string]any{"mode": "a", SchedulingArg: map[string]any{"clusters": []any{"local"}}}, nil)}
		}, map[string]any{"mode": "b"}, map[string]any{"mode": "a"}, nil},
		{"an addon installed without parameters had none", func(t *testing.T) []client.Object {
			return []client.Object{installedWithPlan(t, nil)}
		}, map[string]any{"mode": "b"}, map[string]any{}, nil},
		{"still without parameters", func(t *testing.T) []client.Object {
			return []client.Object{installedWithPlan(t, nil)}
		}, nil, nil, nil},
		{"scheduling is not a parameter change", func(t *testing.T) []client.Object {
			return []client.Object{installedWithPlan(t, nil), argsSecret(t, map[string]any{"mode": "b", SchedulingArg: map[string]any{"nodeSelector": map[string]any{"a": "b"}}}, map[string]any{"mode": "a"})}
		}, map[string]any{"mode": "b"}, map[string]any{"mode": "a"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := &InstallPackage{Meta: Meta{Name: "kit", Version: "2.0.0"}, Plan: &Plan{}}
			require.NoError(t, ReadPreviousParameters(ctx, icClient(interceptor.Funcs{}, tc.objs(t)...), pkg, tc.args))
			assert.Equal(t, tc.wantParams, pkg.PreviousParameters)
			assert.Equal(t, tc.wantScenarios, pkg.PreviousScenarios)
			assert.Equal(t, tc.wantScenarios, pkg.Plan.PreviousScenarios, "the plan records them, to carry forward")
		})
	}
	t.Run("a read that fails", func(t *testing.T) {
		cli := icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errICBoom
		}})
		assert.ErrorIs(t, ReadPreviousParameters(ctx, cli, &InstallPackage{Meta: Meta{Name: "kit"}}, nil), errICBoom)
	})
}

func TestRenderArgsSecretRecordsThePreviousParameters(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "kit"}}
	sec := RenderArgsSecret(pkg, map[string]any{"mode": "b"})
	assert.NotContains(t, sec.Object["data"], AddonPreviousParameterDataKey)

	pkg.PreviousParameters = map[string]any{"mode": "a"}
	sec = RenderArgsSecret(pkg, map[string]any{"mode": "b"})
	data := sec.Object["data"].(map[string]any)
	assert.Contains(t, data, AddonPreviousParameterDataKey)
	assert.Contains(t, data, AddonParameterDataKey)
}

const parameterisedTemplate = `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	metadata: annotations: {
		if context.addon.previousParameters != _|_ {
			if context.addon.previousParameters.mode != _|_ {
				"previous-mode": context.addon.previousParameters.mode
			}
		}
		if context.addon.previousScenarios != _|_ {
			if context.addon.previousScenarios.b {
				"was-b": "true"
			}
		}
	}
	spec: components: [{name: "app", type: "webservice", properties: image: parameter.mode}]
}
`

func parameterisedPackage(t *testing.T, version string) *InstallPackage {
	t.Helper()
	pkg := icConditioned(t, "kit", version, `scenarios: b: {when: parameter.mode == "b", example: parameter: mode: "b"}`, "parameter: {mode: *\"a\" | string}\n")
	pkg.AppTemplate = nil
	pkg.AppCueTemplate = ElementFile{Name: "template.cue", Data: parameterisedTemplate}
	return pkg
}

// The CLI records the parameters a change came from in the args Secret, and
// carries them forward until the next change, whatever the version.
func TestICEnableRecordsThePreviousParameters(t *testing.T) {
	ctx := context.Background()
	cli := icClient(interceptor.Funcs{})
	enable := func(version string, args map[string]any) (*v1beta1.Application, *corev1.Secret) {
		h := NewAddonInstaller(ctx, cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, args, nil, nil, SkipValidateVersion)
		_, err := h.enableAddon(ctx, parameterisedPackage(t, version))
		require.NoError(t, err)
		app := &v1beta1.Application{}
		require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-kit"}, app))
		sec := &corev1.Secret{}
		if err := cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: addonutil.Addon2SecName("kit")}, sec); err != nil {
			sec = nil
		}
		return app, sec
	}

	app, _ := enable("1.0.0", nil)
	assert.NotContains(t, app.Annotations, "previous-mode", "a fresh install has none")

	app, sec := enable("1.0.0", map[string]any{"mode": "b"})
	assert.NotContains(t, app.Annotations, "previous-mode", "the install had no mode")
	assert.NotContains(t, app.Annotations, "was-b")
	require.NotNil(t, sec)
	assert.JSONEq(t, `{}`, string(sec.Data[AddonPreviousParameterDataKey]))

	app, sec = enable("1.0.0", map[string]any{"mode": "c"})
	assert.Equal(t, "b", app.Annotations["previous-mode"])
	assert.Equal(t, "true", app.Annotations["was-b"])
	assert.JSONEq(t, `{"mode":"b"}`, string(sec.Data[AddonPreviousParameterDataKey]))
	assert.NotContains(t, app.Annotations[AnnotationAddonPlan], `"mode"`, "parameters stay out of the Application")

	again, sec := enable("1.1.0", map[string]any{"mode": "c"})
	assert.Equal(t, "b", again.Annotations["previous-mode"], "a change of version alone carries them forward")
	assert.Equal(t, "true", again.Annotations["was-b"])
	assert.Equal(t, app.Spec, again.Spec)
	assert.JSONEq(t, `{"mode":"b"}`, string(sec.Data[AddonPreviousParameterDataKey]))
}
