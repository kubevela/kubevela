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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// ownedCrateApp is the Application the render service writes for a crate.
func ownedCrateApp(name string, annotations map[string]string) *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name:        "crate-" + name,
		Namespace:   velatypes.DefaultKubeVelaNS,
		Labels:      map[string]string{velatypes.LabelDefinitionCrate: name},
		Annotations: annotations,
	}}
}

// crateComponentDef is a crate-backed ComponentDefinition as the render
// service stamps it and its crate Application applies it, with extra labels.
func crateComponentDef(crate, apiVersion, name, namespace string, labels, annotations map[string]string) *v1beta1.ComponentDefinition {
	l := naming.IdentityLabels(crate, apiVersion, name)
	l[oam.LabelAppName], l[oam.LabelAppNamespace] = "crate-"+crate, velatypes.DefaultKubeVelaNS
	for k, v := range labels {
		l[k] = v
	}
	a := map[string]string{naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)}
	for k, v := range annotations {
		a[k] = v
	}
	return &v1beta1.ComponentDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.ComponentDefinitionKind},
		ObjectMeta: metav1.ObjectMeta{Name: naming.DefinitionName(crate, apiVersion, name), Namespace: namespace, Labels: l, Annotations: a},
		Spec:       v1beta1.ComponentDefinitionSpec{Crate: crate, APIVersion: apiVersion},
	}
}

// cells strips a table's padding, leaving the tab between cells.
func cells(s string) string {
	s = regexp.MustCompile(` +\t`).ReplaceAllString(s, "\t")
	return regexp.MustCompile(`[ \t]+\n`).ReplaceAllString(s, "\n")
}

func installedCratesClient(objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).Build()
}

// s3Installed is crate s3 1.2.0 from registry catalog: v1 kept deprecated,
// v2 installed from module kit-defs, v3 switched off.
func s3Installed() []client.Object {
	return []client.Object{
		ownedCrateApp("s3", map[string]string{
			velatypes.AnnoCrateVersion:     "1.2.0",
			velatypes.AnnoCrateLines:       `{"v1":false,"v2":true,"v3":false}`,
			velatypes.AnnoCrateLineSources: `{"v2":{"name":"kit-defs","version":"2.3.0","registry":"catalog"}}`,
			velatypes.AnnoCrateOrigin:      `{"name":"s3","version":"1.2.0","registry":"catalog","range":"~1.2.0"}`,
		}),
		crateComponentDef("s3", "v1", "bucket", velatypes.DefaultKubeVelaNS,
			map[string]string{oam.LabelDefinitionDeprecated: "true"}, map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:aws@2.0.0"}),
		crateComponentDef("s3", "v2", "bucket", velatypes.DefaultKubeVelaNS, nil, nil),
		crateComponentDef("s3", "v2", "policy", velatypes.DefaultKubeVelaNS, nil, nil),
	}
}

// fakeVersions lists published versions per crate.
type fakeVersions map[string][]string

func (f fakeVersions) list(_ context.Context, _, name string) ([]string, error) {
	if v, ok := f[name]; ok {
		return v, nil
	}
	return nil, errors.New("not found")
}

func TestCrateListShowsInstalledCrates(t *testing.T) {
	objs := append(s3Installed(),
		// Applied without an owned Application.
		crateComponentDef("rds", "v1", "db", "team-a", nil, nil),
	)
	var out bytes.Buffer
	require.NoError(t, (&crateListOptions{}).run(context.Background(), installedCratesClient(objs...), &out))
	assert.Equal(t, "NAME\tVERSION\tLINES\tREGISTRY\tDEFINITIONS\n"+
		"rds\t\tv1\t\t1\n"+
		"s3\t1.2.0\tv1,v2\tcatalog\t3\n", cells(out.String()))
}

func TestCrateListWithNoCrates(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, (&crateListOptions{}).run(context.Background(), installedCratesClient(), &out))
	assert.Equal(t, "No crate found.\n", cells(out.String()))
}

func TestCrateListShowsPublishedVersions(t *testing.T) {
	objs := append(s3Installed(), crateComponentDef("rds", "v1", "db", "team-a", nil, nil))
	var out bytes.Buffer
	o := &crateListOptions{showVersions: true, versions: fakeVersions{"s3": {"1.3.0", "1.2.0", "1.1.0", "1.0.0"}}.list}
	require.NoError(t, o.run(context.Background(), installedCratesClient(objs...), &out))
	assert.Contains(t, out.String(), "AVAILABLE-VERSIONS")
	assert.Contains(t, out.String(), "[1.2.0, 1.3.0, 1.1.0, ...]")
	assert.NotContains(t, out.String(), "Warning", "rds has no registry to look it up in")
}

// A registry error can name a URL with a credential in it, which the warning leaves out.
func TestCrateListWarningLeavesOutURLCredentials(t *testing.T) {
	var out bytes.Buffer
	o := &crateListOptions{showVersions: true, versions: func(context.Context, string, string) ([]string, error) {
		return nil, errors.New("list tags of https://git:s3cret@git.example.com/team.git: authentication required")
	}}
	require.NoError(t, o.run(context.Background(), installedCratesClient(s3Installed()...), &out))
	assert.Contains(t, out.String(), "Warning: crate s3: list tags of https://git.example.com/team.git")
	assert.NotContains(t, out.String(), "s3cret")
}

func TestCrateDescribeAnInstalledCrate(t *testing.T) {
	var out bytes.Buffer
	o := &crateDescribeOptions{crate: "s3"}
	require.NoError(t, o.run(context.Background(), func() (client.Client, error) { return installedCratesClient(s3Installed()...), nil }, &out))
	assert.Equal(t, "s3: installed (1.2.0)\n"+
		"Registry: catalog\n"+
		"Range: ~1.2.0\n"+
		"\n"+
		"LINE\tSTATE\tSOURCE\n"+
		"v1\tdeprecated\n"+
		"v2\tinstalled\tkit-defs@2.3.0\n"+
		"v3\toff\n"+
		"\n"+
		"DEFINITION\tTYPE\tNAMESPACE\tLIFECYCLE\n"+
		"s3/v1/bucket\tComponentDefinition\tvela-system\tdeprecated: left out by addon aws@2.0.0\n"+
		"s3/v2/bucket\tComponentDefinition\tvela-system\n"+
		"s3/v2/policy\tComponentDefinition\tvela-system\n", cells(out.String()))
}

func TestCrateDescribeACrateNotInstalled(t *testing.T) {
	o := &crateDescribeOptions{crate: "rds"}
	err := o.run(context.Background(), func() (client.Client, error) { return installedCratesClient(s3Installed()...), nil }, &bytes.Buffer{})
	require.Error(t, err)
	assert.Equal(t, "crate rds is not installed", err.Error())
}

func TestCrateDescribeACrateDirectory(t *testing.T) {
	dir := writeSchemaCrate(t, "1.3.0", "region: string")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "_crate.cue"), []byte("crate: \"s3\"\nversion: \"1.3.0\"\nsystem: vela: \">=1.12.0\"\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "v2"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "v2", "_version.cue"), []byte("apiVersion: \"v2\"\nenabled: false\nsource: {name: \"kit-defs\", version: \"^2.0.0\"}\nsystem: kubernetes: \">=1.31.0\"\n"), 0o600))

	var out bytes.Buffer
	o := &crateDescribeOptions{crate: dir}
	require.NoError(t, o.run(context.Background(), func() (client.Client, error) { return nil, errors.New("no cluster") }, &out))
	assert.Equal(t, "s3: local (1.3.0)\n"+
		"Type: cue\n"+
		"Requires: vela >=1.12.0\n"+
		"\n"+
		"LINE\tSTATE\tSOURCE\tREQUIRES\n"+
		"v1\ton\n"+
		"v2\toff\tkit-defs@^2.0.0\tkubernetes >=1.31.0\n"+
		"\n"+
		"DEFINITION\tTYPE\tLIFECYCLE\n"+
		"s3/v1/bucket\tComponentDefinition\n", cells(out.String()))
}

// writeSchemaCrate writes crate s3 at version with one line v1 whose bucket
// definition declares parameter.
func writeSchemaCrate(t *testing.T, version, parameter string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"_crate.cue":      fmt.Sprintf("crate:  \"s3\"\nversion: %q\n", version),
		"v1/_version.cue": "apiVersion: \"v1\"\n",
		"v1/definitions/bucket.yaml": `apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: bucket
spec:
  schematic:
    cue:
      template: |
        import "strings"
        output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: strings.ToLower(context.name)}
        parameter: {
          ` + strings.ReplaceAll(parameter, "\n", "\n          ") + `
        }
`,
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	return dir
}

// A crate with no registry, applied from local files, is not looked up in the
// default registry, where a crate of the same name may be another one.
func TestCrateListLooksUpNoVersionsForACrateWithNoRegistry(t *testing.T) {
	objs := []client.Object{crateComponentDef("rds", "v1", "db", "team-a", nil, nil)}
	var out bytes.Buffer
	o := &crateListOptions{showVersions: true, versions: fakeVersions{"rds": {"9.0.0"}}.list}
	require.NoError(t, o.run(context.Background(), installedCratesClient(objs...), &out))
	assert.Equal(t, "NAME\tVERSION\tLINES\tREGISTRY\tDEFINITIONS\tAVAILABLE-VERSIONS\n"+
		"rds\t\tv1\t\t1\t-\n", cells(out.String()))
}
