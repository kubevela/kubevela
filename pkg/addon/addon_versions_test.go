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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// versionedTemplate runs a migration step only when upgrading from 1.x, and
// reads both versions from its resources and outputs.
const versionedTemplate = `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	spec: {
		components: [{name: "app", type: "webservice", properties: image: "kit:" + context.addon.targetVersion.semver}]
		if context.addon.previousVersion != _|_ {
			if context.addon.previousVersion.major < 2 {
				workflow: steps: [
					{name: "migrate-from-1", type: "apply-object", properties: value: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "kit-migrated"}},
					{name: "deploy", type: "deploy", properties: policies: []},
				]
			}
		}
	}
}
outputs: {
	if context.addon.previousVersion != _|_ {
		"from": {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "kit-from", namespace: "vela-system"}, data: version: context.addon.previousVersion.semver}
	}
}
`

const versionedResource = `output: {
	type: "k8s-objects"
	name: "versions"
	properties: objects: [{
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: name: "kit-versions"
		data: {
			target: context.addon.targetVersion.semver
			if context.addon.previousVersion != _|_ {
				previous: context.addon.previousVersion.semver
			}
		}
	}]
}
`

func versionedPackage(version string) *InstallPackage {
	return &InstallPackage{
		Meta:           Meta{Name: "kit", Version: version},
		AppCueTemplate: ElementFile{Name: "template.cue", Data: versionedTemplate},
		CUETemplates:   []ElementFile{{Name: "versions.cue", Data: versionedResource}},
	}
}

func installedKit(version, previous string) *v1beta1.Application {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "addon-kit", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{oam.LabelAddonName: "kit", oam.LabelAddonVersion: version},
	}}
	if previous != "" {
		app.Annotations = map[string]string{oam.AnnotationAddonPreviousVersion: previous}
	}
	return app
}

func TestVersionContext(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     map[string]any
	}{
		{"plain", "2.0.8", map[string]any{"semver": "2.0.8", "major": int64(2), "minor": int64(0), "patch": int64(8)}},
		{"v-prefixed", "v1.20.15", map[string]any{"semver": "1.20.15", "major": int64(1), "minor": int64(20), "patch": int64(15)}},
		{"pre-release and build", "v2.0.0-rc.1+b7", map[string]any{"semver": "2.0.0-rc.1+b7", "major": int64(2), "minor": int64(0), "patch": int64(0)}},
		{"not semver", "latest", map[string]any{"semver": "latest"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, versionContext(tc.in))
		})
	}
}

func TestPreviousAddonVersion(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		installed *v1beta1.Application
		target    string
		want      string
	}{
		{"fresh install", nil, "2.0.8", ""},
		{"upgrade", installedKit("1.20.15", ""), "2.0.8", "1.20.15"},
		{"re-render at the same version carries it forward", installedKit("2.0.8", "1.20.15"), "2.0.8", "1.20.15"},
		{"re-render with none recorded stays absent", installedKit("2.0.8", ""), "2.0.8", ""},
		{"second upgrade replaces it", installedKit("2.0.8", "1.20.15"), "3.0.0", "2.0.8"},
		{"downgrade", installedKit("2.0.8", "1.20.15"), "1.20.15", "2.0.8"},
		{"installed version not recorded", installedKit("", "1.20.15"), "2.0.8", "1.20.15"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var objs []client.Object
			if tc.installed != nil {
				objs = append(objs, tc.installed)
			}
			got, err := PreviousAddonVersion(ctx, icClient(interceptor.Funcs{}, objs...), "kit", tc.target)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
	t.Run("a read that fails", func(t *testing.T) {
		cli := icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errICBoom
		}})
		_, err := PreviousAddonVersion(ctx, cli, "kit", "2.0.8")
		assert.ErrorIs(t, err, errICBoom)
	})
}

func TestTemplateContextCarriesAddonVersions(t *testing.T) {
	pkg := versionedPackage("v2.0.8")
	src, err := addonCueTemplateRender{addon: pkg}.formatContext()
	require.NoError(t, err)
	assert.Contains(t, src, `"targetVersion":{"major":2,"minor":0,"patch":8,"semver":"2.0.8"}}`)
	assert.Contains(t, src, `"version":"v2.0.8"`, "context.metadata is as metadata.yaml writes it")

	pkg.PreviousVersion = "1.20.15"
	src, err = addonCueTemplateRender{addon: pkg}.formatContext()
	require.NoError(t, err)
	assert.Contains(t, src, `"previousVersion":{"major":1,"minor":20,"patch":15,"semver":"1.20.15"}`)
}

func TestRenderAppSeesAddonVersions(t *testing.T) {
	ctx := context.Background()
	render := func(t *testing.T, version, previous string) (*v1beta1.Application, map[string]string, []string) {
		t.Helper()
		pkg := versionedPackage(version)
		pkg.PreviousVersion = previous
		app, aux, err := RenderApp(ctx, pkg, nil, nil)
		require.NoError(t, err)
		var names []string
		for _, o := range aux {
			names = append(names, o.GetName())
		}
		return app, app.Annotations, names
	}

	t.Run("fresh install: absent, and the nested guard renders", func(t *testing.T) {
		app, annotations, aux := render(t, "2.0.8", "")
		assert.NotContains(t, annotations, oam.AnnotationAddonPreviousVersion)
		assert.Nil(t, app.Spec.Workflow)
		assert.Empty(t, aux)
		assert.JSONEq(t, `{"objects":[{"apiVersion":"v1","data":{"target":"2.0.8"},"kind":"ConfigMap","metadata":{"name":"kit-versions"}}]}`,
			string(app.Spec.Components[1].Properties.Raw))
	})
	t.Run("upgrade from 1.x: recorded, and the migration runs", func(t *testing.T) {
		app, annotations, aux := render(t, "2.0.8", "1.20.15")
		assert.Equal(t, "1.20.15", annotations[oam.AnnotationAddonPreviousVersion])
		require.NotNil(t, app.Spec.Workflow)
		assert.Equal(t, "migrate-from-1", app.Spec.Workflow.Steps[0].Name)
		assert.Equal(t, []string{"kit-from"}, aux)
		assert.Contains(t, string(app.Spec.Components[1].Properties.Raw), `"previous":"1.20.15"`)
	})
	t.Run("upgrade from 2.x: recorded, and the migration does not run", func(t *testing.T) {
		app, annotations, _ := render(t, "3.0.0", "2.0.8")
		assert.Equal(t, "2.0.8", annotations[oam.AnnotationAddonPreviousVersion])
		assert.Nil(t, app.Spec.Workflow)
	})
}

// The CLI reads the installed addon Application, so the version an upgrade
// came from stays visible on every later enable until the next change.
func TestICEnableRecordsThePreviousVersion(t *testing.T) {
	ctx := context.Background()
	cli := icClient(interceptor.Funcs{}, installedKit("1.20.15", ""))
	stored := func() *v1beta1.Application {
		app := &v1beta1.Application{}
		require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-kit"}, app))
		return app
	}
	enable := func(version string) *v1beta1.Application {
		h := icInstaller(cli, nil, SkipValidateVersion)
		_, err := h.enableAddon(ctx, versionedPackage(version))
		require.NoError(t, err)
		return stored()
	}

	upgraded := enable("2.0.8")
	assert.Equal(t, "1.20.15", upgraded.Annotations[oam.AnnotationAddonPreviousVersion])
	require.NotNil(t, upgraded.Spec.Workflow)
	assert.Equal(t, "migrate-from-1", upgraded.Spec.Workflow.Steps[0].Name)

	again := enable("2.0.8")
	assert.Equal(t, "1.20.15", again.Annotations[oam.AnnotationAddonPreviousVersion])
	assert.Equal(t, upgraded.Spec, again.Spec, "a re-enable at the same version renders the same Application")

	next := enable("3.0.0")
	assert.Equal(t, "2.0.8", next.Annotations[oam.AnnotationAddonPreviousVersion])
	assert.Nil(t, next.Spec.Workflow)

	back := enable("2.0.8")
	assert.Equal(t, "3.0.0", back.Annotations[oam.AnnotationAddonPreviousVersion], "a downgrade records the version it came from")
}

func TestICEnableFreshInstallHasNoPreviousVersion(t *testing.T) {
	ctx := context.Background()
	cli := icClient(interceptor.Funcs{})
	h := icInstaller(cli, nil, SkipValidateVersion)
	_, err := h.enableAddon(ctx, versionedPackage("2.0.8"))
	require.NoError(t, err)
	app := &v1beta1.Application{}
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-kit"}, app))
	assert.NotContains(t, app.Annotations, oam.AnnotationAddonPreviousVersion)
	assert.Nil(t, app.Spec.Workflow)
}

func TestLintAddonWarnsOnAVersionThatIsNotSemver(t *testing.T) {
	findings, err := LintAddon(context.Background(), &InstallPackage{Meta: Meta{Name: "kit", Version: "latest"}})
	require.NoError(t, err)
	assert.Equal(t, []LintFinding{{Severity: LintWarning, Path: MetadataFileName + ": version",
		Message: `"latest" is not a semantic version, so templates cannot compare context.addon versions against it`}}, findings)

	findings, err = LintAddon(context.Background(), &InstallPackage{Meta: Meta{Name: "kit", Version: "v2.0.8"}})
	require.NoError(t, err)
	assert.Empty(t, findings)
}
