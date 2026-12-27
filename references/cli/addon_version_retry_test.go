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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

const retryDefinition = `apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: retry-bucket
  namespace: vela-system
spec:
  workload:
    type: autodetects.core.oam.dev
  schematic:
    cue:
      template: |
        output: {apiVersion: "v1", kind: "ConfigMap"}
        parameter: {}
`

func retryChart(t *testing.T, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range map[string]string{
		"Chart.yaml":    "apiVersion: v2\nname: retry\nversion: " + version + "\n",
		"metadata.yaml": "name: retry\nversion: " + version + "\ndescription: An addon.\n",
		"metadata.cue": `upgrades: breaking: [{name: "v1", from: "<1.0.0", to: ">=1.0.0", message: "1.0 renames the bucket"}]
`,
		"template.cue":            "package main\n\noutput: {\n\tapiVersion: \"core.oam.dev/v1beta1\"\n\tkind: \"Application\"\n\tspec: components: []\n}\n",
		"definitions/bucket.yaml": retryDefinition,
	} {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: "retry/" + name, Mode: 0o600, Size: int64(len(data))}))
		_, err := tw.Write([]byte(data))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

// retryRegistry serves addon retry at 2.0.0, which the hub is too old for, and
// at 1.0.0, which it is not.
func retryRegistry(t *testing.T) pkgaddon.Registry {
	t.Helper()
	var url string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.yaml":
			_, _ = fmt.Fprintf(w, `apiVersion: v1
entries:
  retry:
  - {apiVersion: v2, name: retry, version: 2.0.0, urls: ["%[1]s/retry-2.0.0.tgz"], annotations: {system.vela: ">=1.99.0"}}
  - {apiVersion: v2, name: retry, version: 1.0.0, urls: ["%[1]s/retry-1.0.0.tgz"], annotations: {system.vela: ">=1.9.0"}}
`, url)
		case "/retry-2.0.0.tgz":
			_, _ = w.Write(retryChart(t, "2.0.0"))
		case "/retry-1.0.0.tgz":
			_, _ = w.Write(retryChart(t, "1.0.0"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	url = server.URL
	return pkgaddon.Registry{Name: "retry", Helm: &pkgaddon.HelmSource{URL: url}}
}

// The version offered in place of one the hub is too old for is enabled with
// the flags the command was given, and waited for.
func TestEnableTheOfferedVersionKeepsTheFlags(t *testing.T) {
	foreign := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "retry-bucket", Namespace: types.DefaultKubeVelaNS}}
	older := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-retry", Namespace: types.DefaultKubeVelaNS,
		Labels:      map[string]string{oam.LabelAddonName: "retry", oam.LabelAddonVersion: "0.9.0", oam.LabelAddonRegistry: "retry"},
		Annotations: map[string]string{oam.AnnotationAddonInstalledVersion: "0.9.0"}},
		Status: common2.AppStatus{Phase: common2.ApplicationRunning}}

	cases := map[string]struct {
		flags   func()
		objs    []client.Object
		phase   common2.ApplicationPhase
		err     string
		version string
	}{
		"no flags":                     {phase: common2.ApplicationRunning, version: "1.0.0"},
		"--dry-run writes nothing":     {flags: func() { dryRun = true }},
		"a conflict without the flag":  {objs: []client.Object{foreign}, err: "retry-bucket"},
		"--override-definitions":       {flags: func() { overrideDefs = true }, objs: []client.Object{foreign}, phase: common2.ApplicationRunning, version: "1.0.0"},
		"--acknowledge":                {flags: func() { acknowledged = []string{"v1"} }, objs: []client.Object{older}, version: "1.0.0"},
		"it reports a failed workflow": {phase: common2.ApplicationWorkflowFailed, err: "Enabling failed", version: "1.0.0"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			skip, yes, override, dry, acks, stdin := skipValidate, yes2all, overrideDefs, dryRun, acknowledged, os.Stdin
			t.Cleanup(func() {
				skipValidate, yes2all, overrideDefs, dryRun, acknowledged, os.Stdin = skip, yes, override, dry, acks, stdin
			})
			skipValidate, yes2all, overrideDefs, dryRun, acknowledged = false, false, false, false, nil
			if tc.flags != nil {
				tc.flags()
			}
			r, w, err := os.Pipe()
			require.NoError(t, err)
			_, err = w.WriteString("y\n")
			require.NoError(t, err)
			require.NoError(t, w.Close())
			os.Stdin = r

			ctx := context.Background()
			core := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: types.KubeVelaControllerDeployment, Namespace: types.DefaultKubeVelaNS,
				Labels: map[string]string{oam.LabelControllerName: oam.ApplicationControllerName}},
				Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: types.DefaultKubeVelaReleaseName, Image: "oamdev/vela-core:v1.12.0"}}}}}}
			objs := []client.Object{core}
			for _, o := range tc.objs {
				objs = append(objs, o.DeepCopyObject().(client.Object))
			}
			cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).WithStatusSubresource(&v1beta1.Application{}).WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if err := c.Create(ctx, obj, opts...); err != nil {
						return err
					}
					app, ok := obj.(*v1beta1.Application)
					if !ok {
						return nil
					}
					app.Status.Phase = tc.phase
					return c.Status().Update(ctx, app)
				},
			}).Build()
			require.NoError(t, pkgaddon.NewRegistryDataStore(cli).AddRegistry(ctx, retryRegistry(t)))

			out := icStdout(t, func() {
				_, err = enableAddon(ctx, cli, nil, nil, "retry", "", map[string]interface{}{})
			})
			assert.Contains(t, out, "Install retry(v1.0.0)")
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err)
			} else {
				assert.NoError(t, err)
			}

			app := &v1beta1.Application{}
			got := cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: "addon-retry"}, app)
			if tc.version == "" {
				assert.True(t, apierrors.IsNotFound(got), "the addon's Application was written")
				return
			}
			require.NoError(t, got)
			assert.Equal(t, tc.version, app.Labels[oam.LabelAddonVersion])
		})
	}
}
