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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

// writeLocalCrate lays out crate s3 under a temp dir and returns the dir: a
// crate-level auxiliary ConfigMap, a v1 line with its own auxiliary and the
// label trait, and a v2 line with the label trait. major picks the line, v1
// by default.
func writeLocalCrate(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "s3")
	files := map[string]string{
		"_crate.cue":                "crate:   \"s3\"\nversion: \"1.0.0\"\nparameter: major: *1 | 2\n",
		"auxiliary/info.yaml":       "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: s3-info\n",
		"v1/_version.cue":           "apiVersion: \"v1\"\nenabled: parameter.major == 1\n",
		"v1/auxiliary/class.yaml":   "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: s3-class\n",
		"v1/definitions/label.cue":  crateLabelTrait,
		"v2/_version.cue":           "apiVersion: \"v2\"\nenabled: parameter.major == 2\n",
		"v2/definitions/label.cue":  crateLabelTrait,
		"v2/definitions/second.cue": strings.ReplaceAll(crateLabelTrait, `"label"`, `"second"`),
	}
	for rel, content := range files {
		p := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return root
}

// localDeployOptions deploys dir with no registry configured, reading a
// stub hub and nothing held of the crate.
func localDeployOptions(dir string) *crateDeployOptions {
	return &crateDeployOptions{
		dir:       dir,
		namespace: "platform",
		dryRun:    true,
		hub: func() (pkgcrate.Cluster, pkgcrate.Facts, error) {
			return pkgcrate.Cluster{KubernetesVersion: pkgcrate.Version{Major: 1, Minor: 31, GitVersion: "v1.31.0"}}, pkgcrate.Facts{}, nil
		},
		held: func(context.Context, string) ([]pkgcrate.Installed, error) { return nil, nil },
	}
}

// printedCrate reads a dry run's output: the deploy Application and the owned
// Application its one component holds.
func printedCrate(t *testing.T, out []byte) (*v1beta1.Application, *unstructured.Unstructured) {
	t.Helper()
	var app v1beta1.Application
	require.NoError(t, yaml.Unmarshal(out, &app), string(out))
	require.Len(t, app.Spec.Components, 1)
	var props struct {
		Objects []map[string]interface{} `json:"objects"`
	}
	require.NoError(t, json.Unmarshal(app.Spec.Components[0].Properties.Raw, &props))
	require.Len(t, props.Objects, 1)
	return &app, &unstructured.Unstructured{Object: props.Objects[0]}
}

func ownedTierNames(t *testing.T, owned *unstructured.Unstructured) []string {
	t.Helper()
	comps, _, err := unstructured.NestedSlice(owned.Object, "spec", "components")
	require.NoError(t, err)
	var names []string
	for _, c := range comps {
		names = append(names, c.(map[string]interface{})["name"].(string))
	}
	return names
}

// A crate directory renders on the machine running the CLI, into the same
// crate-<name>-deploy Application with the owned Application already in it,
// held by a k8s-objects component: no registry and no type: crate component,
// so neither a registry nor the EnableCrateComponent gate is needed.
func TestCrateDeployFromADirectory(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	var out bytes.Buffer
	require.NoError(t, localDeployOptions(writeLocalCrate(t)).run(context.Background(), cli, &out))

	app, owned := printedCrate(t, out.Bytes())
	assert.Equal(t, "crate-s3-deploy", app.Name)
	assert.Equal(t, "platform", app.Namespace)
	assert.Equal(t, "s3", app.Spec.Components[0].Name)
	assert.Equal(t, "k8s-objects", app.Spec.Components[0].Type)

	assert.Equal(t, "Application", owned.GetKind())
	assert.Equal(t, "crate-s3", owned.GetName())
	assert.Equal(t, velatypes.DefaultKubeVelaNS, owned.GetNamespace())
	assert.Equal(t, "s3", owned.GetLabels()[velatypes.LabelDefinitionCrate])
	assert.Equal(t, "1.0.0", owned.GetAnnotations()[velatypes.AnnoDefinitionCrateVersion])
	assert.JSONEq(t, `{"v1":true,"v2":false}`, owned.GetAnnotations()[velatypes.AnnoDefinitionCrateLines])
	assert.JSONEq(t, `{"name":"s3","version":"1.0.0","registry":"local"}`, owned.GetAnnotations()[velatypes.AnnoDefinitionCrateSource],
		"the crate records that it came from a local directory, as a local addon does")
	assert.Equal(t, []string{"s3-aux", "s3-v1-aux", "s3-v1-defs"}, ownedTierNames(t, owned))

	comps, _, _ := unstructured.NestedSlice(owned.Object, "spec", "components")
	defs := comps[2].(map[string]interface{})["properties"].(map[string]interface{})["objects"].([]interface{})
	def := &unstructured.Unstructured{Object: defs[0].(map[string]interface{})}
	assert.Equal(t, "platform", def.GetNamespace(), "definitions install into the deploy Application's namespace")
	assert.Equal(t, "v1", def.GetLabels()[velatypes.LabelDefinitionCrateAPIVersion])

	assert.Equal(t, 0, countApplications(t, cli), "a dry run applies nothing")
}

// ownedRuntimeTopology is the properties of the owned Application's
// crate-runtime policy.
func ownedRuntimeTopology(t *testing.T, owned *unstructured.Unstructured) map[string]interface{} {
	t.Helper()
	policies, _, err := unstructured.NestedSlice(owned.Object, "spec", "policies")
	require.NoError(t, err)
	for _, p := range policies {
		if policy := p.(map[string]interface{}); policy["name"] == "crate-runtime" {
			return policy["properties"].(map[string]interface{})
		}
	}
	t.Fatalf("owned Application has no crate-runtime policy")
	return nil
}

// Auxiliary objects that set no placement follow the installer's clusters,
// and every cluster when none is given.
func TestCrateDeployFromADirectoryPlacesUnmarkedAuxiliary(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	var out bytes.Buffer
	require.NoError(t, localDeployOptions(writeLocalCrate(t)).run(context.Background(), cli, &out))
	_, owned := printedCrate(t, out.Bytes())
	assert.Equal(t, map[string]interface{}{"clusterLabelSelector": map[string]interface{}{}}, ownedRuntimeTopology(t, owned))

	o := localDeployOptions(writeLocalCrate(t))
	o.clusters = []string{"spoke-a"}
	out.Reset()
	require.NoError(t, o.run(context.Background(), cli, &out))
	_, owned = printedCrate(t, out.Bytes())
	assert.Equal(t, map[string]interface{}{"clusters": []interface{}{"spoke-a"}}, ownedRuntimeTopology(t, owned))
}

// --set gives the crate its parameters, and its lines decide over them.
func TestCrateDeployFromADirectoryDecidesLinesFromSet(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	o := localDeployOptions(writeLocalCrate(t))
	o.set = []string{"major=2"}
	var out bytes.Buffer
	require.NoError(t, o.run(context.Background(), cli, &out))

	_, owned := printedCrate(t, out.Bytes())
	assert.Equal(t, []string{"s3-aux", "s3-v2-defs"}, ownedTierNames(t, owned))
	assert.JSONEq(t, `{"v1":false,"v2":true}`, owned.GetAnnotations()[velatypes.AnnoDefinitionCrateLines])
}

func TestCrateDeployFromADirectoryLineAndNoAuxiliary(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	o := localDeployOptions(writeLocalCrate(t))
	o.line = "v1"
	o.noAuxiliary = true
	var out bytes.Buffer
	require.NoError(t, o.run(context.Background(), cli, &out))

	_, owned := printedCrate(t, out.Bytes())
	assert.Equal(t, []string{"s3-v1-defs"}, ownedTierNames(t, owned))

	o = localDeployOptions(writeLocalCrate(t))
	o.set = []string{"major=2"}
	o.line = "v1"
	out.Reset()
	require.NoError(t, o.run(context.Background(), cli, &out))
	_, owned = printedCrate(t, out.Bytes())
	assert.JSONEq(t, `{"v1":false,"v2":false}`, owned.GetAnnotations()[velatypes.AnnoDefinitionCrateLines],
		"--line narrows what the crate decides; it never switches a line on")
}

func TestCrateDeployFromADirectoryRefuses(t *testing.T) {
	testCases := map[string]struct {
		mutate      func(o *crateDeployOptions)
		wantErrPart string
	}{
		"an unknown line": {
			mutate:      func(o *crateDeployOptions) { o.line = "v9" },
			wantErrPart: "crate s3 has no line v9; it has [v1 v2]",
		},
		"a version": {
			mutate:      func(o *crateDeployOptions) { o.version = "1.0.0" },
			wantErrPart: "--version cannot be used with a crate directory",
		},
		"a parameter the crate does not declare": {
			mutate:      func(o *crateDeployOptions) { o.set = []string{"minor=1"} },
			wantErrPart: "minor",
		},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
			o := localDeployOptions(writeLocalCrate(t))
			o.dryRun = false
			tc.mutate(o)
			err := o.run(context.Background(), cli, &bytes.Buffer{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErrPart)
			assert.Equal(t, 0, countApplications(t, cli))
		})
	}
}

// A path that is not a crate directory is not taken for a crate name.
func TestCrateDeployRefusesAPathWithNoCrate(t *testing.T) {
	cmd := NewCrateDeployCommand(common.Args{}, cmdutil.IOStreams{Out: &bytes.Buffer{}})
	dir := t.TempDir()
	cmd.SetArgs([]string{dir})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), dir+" is not a crate directory: it has no _crate.cue")
}

// Deploying the directory again after editing a definition updates the same
// Application in place.
func TestCrateDeployFromADirectoryUpdatesInPlace(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	dir := writeLocalCrate(t)
	deploy := func() {
		o := localDeployOptions(dir)
		o.dryRun = false
		o.timeout = time.Millisecond
		o.pollInterval = time.Millisecond
		var out bytes.Buffer
		err := o.run(context.Background(), cli, &out)
		require.Error(t, err, "nothing reconciles on a fake client, so the wait times out")
		assert.Contains(t, out.String(), "Applied Application platform/crate-s3-deploy")
	}
	deploy()
	file := filepath.Join(dir, "v1", "definitions", "label.cue")
	require.NoError(t, os.WriteFile(file, []byte(strings.ReplaceAll(crateLabelTrait, "Adds a label", "Stamps a label")), 0o600))
	deploy()

	assert.Equal(t, 1, countApplications(t, cli))
	var app v1beta1.Application
	require.NoError(t, cli.Get(context.Background(), types.NamespacedName{Namespace: "platform", Name: "crate-s3-deploy"}, &app))
	raw := string(app.Spec.Components[0].Properties.Raw)
	assert.Contains(t, raw, "Stamps a label")
	assert.NotContains(t, raw, "Adds a label")
}

// The registry form asks the crate component for the same selection.
func TestCrateDeployFromARegistryLineAndNoAuxiliary(t *testing.T) {
	cli := crateDeployClient(t, "catalog")
	var out bytes.Buffer
	o := &crateDeployOptions{
		crate:       "s3",
		namespace:   velatypes.DefaultKubeVelaNS,
		dryRun:      true,
		set:         []string{"major=2", "tier=gold"},
		line:        "v1",
		noAuxiliary: true,
		fetch:       func(context.Context, string, string, string) (*pkgcrate.Crate, error) { return stubCrate(), nil },
	}
	require.NoError(t, o.run(context.Background(), cli, &out))

	var printed v1beta1.Application
	require.NoError(t, yaml.Unmarshal(out.Bytes(), &printed))
	assert.Equal(t, "crate", printed.Spec.Components[0].Type)
	assert.JSONEq(t, `{"crate":"s3","registry":"catalog","version":"","parameters":{"major":2,"tier":"gold"},"lines":{"*":false,"v1":true},"auxiliary":false}`,
		string(printed.Spec.Components[0].Properties.Raw))

	o.line = "v2"
	err := o.run(context.Background(), cli, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate s3 has no line v2; it has [v1]")
}

// --no-auxiliary never removes auxiliary resources a crate already installed.
func TestCrateDeployNoAuxiliaryKeepsInstalledAuxiliary(t *testing.T) {
	owned := func(tiers ...string) client.Object {
		comps := make([]oamcommon.ApplicationComponent, 0, len(tiers))
		for _, tier := range tiers {
			comps = append(comps, oamcommon.ApplicationComponent{Name: tier, Type: "k8s-objects"})
		}
		return &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "crate-s3", Namespace: velatypes.DefaultKubeVelaNS},
			Spec:       v1beta1.ApplicationSpec{Components: comps},
		}
	}
	forms := map[string]func(cli client.Client) *crateDeployOptions{
		"directory": func(client.Client) *crateDeployOptions { return localDeployOptions(writeLocalCrate(t)) },
		"registry": func(client.Client) *crateDeployOptions {
			return &crateDeployOptions{crate: "s3", namespace: "platform", dryRun: true,
				fetch: func(context.Context, string, string, string) (*pkgcrate.Crate, error) { return stubCrate(), nil }}
		},
	}
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			cli := crateDeployClient(t, "catalog")
			require.NoError(t, cli.Create(context.Background(), owned("s3-aux", "s3-v1-defs")))
			o := form(cli)
			o.noAuxiliary = true
			err := o.run(context.Background(), cli, &bytes.Buffer{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "crate s3 has auxiliary resources installed (tier s3-aux); --no-auxiliary would delete them")

			cli = crateDeployClient(t, "catalog")
			require.NoError(t, cli.Create(context.Background(), owned("s3-v1-defs")))
			o = form(cli)
			o.noAuxiliary = true
			require.NoError(t, o.run(context.Background(), cli, &bytes.Buffer{}))
		})
	}
}
