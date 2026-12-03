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
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

// icStdout returns what fn prints to standard output.
func icStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()
	fn()
	require.NoError(t, w.Close())
	return <-done
}

func icEnabledAddon(name string) []client.Object {
	return []client.Object{
		&v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "addon-" + name, Namespace: types.DefaultKubeVelaNS,
				Labels: map[string]string{oam.LabelAddonName: name, oam.LabelAddonVersion: "2.0.0"}},
			Status: common2.AppStatus{Phase: common2.ApplicationRunning},
		},
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "old-bucket", Namespace: types.DefaultKubeVelaNS,
			Labels:          map[string]string{oam.LabelDefinitionDeprecated: "true"},
			Annotations:     map[string]string{oam.AnnotationDefinitionDeprecatedBy: oam.DeprecatedByAddon(name, "2.0.0")},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: "addon-" + name, UID: "u"}}}},
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
			Components: []common2.ApplicationComponent{{Name: "c", Type: "old-bucket"}}}},
	}
}

func icStatusArgs(funcs interceptor.Funcs, objs ...client.Object) common.Args {
	c := common.Args{}
	c.SetClient(fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build())
	return c
}

func TestICAddonOptionsCarryAcknowledgements(t *testing.T) {
	saved := []interface{}{skipValidate, yes2all, overrideDefs, dryRun, acknowledged}
	t.Cleanup(func() {
		skipValidate, yes2all, overrideDefs, dryRun = saved[0].(bool), saved[1].(bool), saved[2].(bool), saved[3].(bool)
		acknowledged = saved[4].([]string)
	})
	skipValidate, yes2all, overrideDefs, dryRun = false, false, false, false

	acknowledged = nil
	assert.Empty(t, addonOptions())
	acknowledged = []string{"lock-format"}
	assert.Len(t, addonOptions(), 1)
	dryRun = true
	assert.Len(t, addonOptions(), 2, "with a dry run too")
}

// The status of an enabled addon lists the definitions it keeps deprecated.
func TestICStatusListsDeprecatedDefinitions(t *testing.T) {
	c := icStatusArgs(interceptor.Funcs{}, icEnabledAddon("crossplane")...)
	var err error
	out := icStdout(t, func() {
		err = statusAddon("crossplane", cmdutil.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil, c)
	})
	require.NoError(t, err)
	assert.Contains(t, out, "Deprecated definitions")
	assert.Contains(t, out, "ComponentDefinition old-bucket: left out by addon crossplane@2.0.0, used by team-a/shop")
}

// What vela addon upgrade prints after an upgrade lists the definitions the
// addon keeps deprecated, or why it cannot.
func TestICDeprecatedDefinitionsReport(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(icEnabledAddon("crossplane")...).Build()
	out, err := deprecatedDefinitionsReport(context.Background(), cli, "crossplane")
	require.NoError(t, err)
	assert.Contains(t, out, "ComponentDefinition old-bucket: left out by addon crossplane@2.0.0, used by team-a/shop")

	failing := fake.NewClientBuilder().WithScheme(common.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("boom")
		},
	}).Build()
	_, err = deprecatedDefinitionsReport(context.Background(), failing, "crossplane")
	require.ErrorContains(t, err, "boom")
}

func TestICStatusReportsDefinitionsItCannotRead(t *testing.T) {
	boom := errors.New("boom")
	c := icStatusArgs(interceptor.Funcs{List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if u, ok := list.(*unstructured.UnstructuredList); ok && strings.HasSuffix(u.GetKind(), "DefinitionList") {
			return boom
		}
		return cl.List(ctx, list, opts...)
	}}, icEnabledAddon("crossplane")...)
	var err error
	_ = icStdout(t, func() {
		err = statusAddon("crossplane", cmdutil.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil, c)
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, boom), "%v", err)
}

// An addon that fails its lint is not packaged.
func TestICPackageRefusesAnAddonThatFailsItsLint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kit")
	for name, data := range map[string]string{
		"metadata.yaml":       "name: kit\nversion: 1.0.0\n",
		"template.cue":        "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"crates/_imports.cue": "imports: [{crate: \"widget-kit\", registry: \"crates\", version: \"1.0.0\"}]\n",
	} {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(data), 0o600))
	}
	cwd := t.TempDir()
	t.Chdir(cwd)

	cmd := NewAddonPackageCommand(common.Args{})
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	err := cmd.RunE(cmd, []string{dir})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fail to package")
	assert.Contains(t, err.Error(), "addon kit fails its lint")
	entries, err := os.ReadDir(cwd)
	require.NoError(t, err)
	assert.Empty(t, entries, "no archive is written")
}

// The status of an enabled addon lists the crate definitions its crate
// Application keeps deprecated, named as Applications write them.
func TestICStatusListsKeptCrateDefinitions(t *testing.T) {
	objs := icEnabledAddon("storage")
	objs[0].(*v1beta1.Application).Spec.Components = []common2.ApplicationComponent{{Name: "crate-aws-s3", Type: "crate",
		Properties: &runtime.RawExtension{Raw: []byte(`{"crate":"aws-s3"}`)}}}
	objs = append(objs,
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "aws-s3-v1-bucket", Namespace: types.DefaultKubeVelaNS,
			Labels: map[string]string{oam.LabelDefinitionDeprecated: "true", types.LabelDefinitionCrate: "aws-s3",
				types.LabelDefinitionCrateAPIVersion: "v1", types.LabelDefinitionName: "bucket"},
			Annotations: map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:storage@2.0.0", types.AnnoDefinitionCrateFullName: "aws-s3-v1-bucket"}},
			Spec: v1beta1.ComponentDefinitionSpec{Crate: "aws-s3", APIVersion: "v1"}},
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "cart", Namespace: "team-b"}, Spec: v1beta1.ApplicationSpec{
			Components: []common2.ApplicationComponent{{Name: "c", Type: "aws-s3/v1/bucket@v1"}}}})
	var err error
	out := icStdout(t, func() {
		err = statusAddon("storage", cmdutil.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil, icStatusArgs(interceptor.Funcs{}, objs...))
	})
	require.NoError(t, err)
	assert.Contains(t, out, "ComponentDefinition old-bucket: left out by addon storage@2.0.0, used by team-a/shop")
	assert.Contains(t, out, "Deprecated crate definitions (kept while in use; the next upgrade removes them once unused):\n"+
		"  ComponentDefinition aws-s3/v1/bucket: left out by addon storage@2.0.0, used by team-b/cart\n")
}
