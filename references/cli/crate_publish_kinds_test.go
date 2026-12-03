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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// registriesClient holds a crate list and an addon list.
func registriesClient(t *testing.T, crates, addons map[string]pkgaddon.Registry) client.Client {
	t.Helper()
	var objs []client.Object
	for cmName, entries := range map[string]map[string]pkgaddon.Registry{pkgcrate.CrateRegistryConfigMap: crates, "vela-addon-registry": addons} {
		data, err := json.Marshal(entries)
		require.NoError(t, err)
		objs = append(objs, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: cmName, Namespace: types.DefaultKubeVelaNS},
			Data:       map[string]string{"registries": string(data)},
		})
	}
	return fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).Build()
}

// recordedChartPush captures what a chart repository publish would upload.
type recordedChartPush struct {
	calls  int
	reg    pkgaddon.Registry
	name   string
	tag    string
	forced bool
}

func (r *recordedChartPush) push(_ context.Context, reg pkgaddon.Registry, name, version string, _ []byte, force bool) error {
	r.calls++
	r.reg, r.name, r.tag, r.forced = reg, name, version, force
	return nil
}

func TestCratePublishToAChartRepository(t *testing.T) {
	museum := pkgaddon.Registry{Name: "museum", Helm: &pkgaddon.HelmSource{URL: "http://chartmuseum.vela-system:8080"}}
	cli := registriesClient(t, nil, map[string]pkgaddon.Registry{"museum": museum})
	ociPush := &recordedPush{}

	t.Run("uploads the chart", func(t *testing.T) {
		rec := &recordedChartPush{}
		o := &cratePublishOptions{dir: publishFixtureDir(t), registry: "museum", push: ociPush.push, pushChart: rec.push,
			chartExists: func(context.Context, pkgaddon.Registry, string, string) (bool, error) { return false, nil }}
		var out bytes.Buffer
		require.NoError(t, o.run(context.Background(), cli, &out))
		assert.Equal(t, 1, rec.calls)
		assert.Equal(t, "s3", rec.name)
		assert.Equal(t, "1.0.0", rec.tag)
		assert.False(t, rec.forced)
		assert.Equal(t, "Published http://chartmuseum.vela-system:8080/charts/s3-1.0.0.tgz\n", out.String())
		assert.Zero(t, ociPush.calls)
	})

	t.Run("refuses a published version without --force", func(t *testing.T) {
		rec := &recordedChartPush{}
		o := &cratePublishOptions{dir: publishFixtureDir(t), registry: "museum", pushChart: rec.push,
			chartExists: func(context.Context, pkgaddon.Registry, string, string) (bool, error) { return true, nil }}
		err := o.run(context.Background(), cli, &bytes.Buffer{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "http://chartmuseum.vela-system:8080/charts/s3-1.0.0.tgz is already published")
		assert.Zero(t, rec.calls)
	})

	t.Run("--force overwrites", func(t *testing.T) {
		rec := &recordedChartPush{}
		o := &cratePublishOptions{dir: publishFixtureDir(t), registry: "museum", pushChart: rec.push, force: true}
		require.NoError(t, o.run(context.Background(), cli, &bytes.Buffer{}))
		assert.True(t, rec.forced)
	})
}

func TestCratePublishRefusesRegistriesItCannotWrite(t *testing.T) {
	cli := registriesClient(t,
		map[string]pkgaddon.Registry{
			"bucket": {Name: "bucket", OSS: &pkgaddon.OSSAddonSource{Endpoint: "oss.example.com", Bucket: "b", Path: "crates"}},
		},
		map[string]pkgaddon.Registry{
			"lab": {Name: "lab", Gitlab: &pkgaddon.GitlabAddonSource{URL: "https://gitlab.com", Repo: "o/r", Path: "crates"}},
			"gh":  {Name: "gh", Git: &pkgaddon.GitAddonSource{URL: "https://github.com/o/r", Path: "crates"}},
		})
	for name, want := range map[string]string{
		"lab":    `registry "lab" is a gitlab repository; publish to it by tagging the repository at the commit holding crates/<name> as <name>-<version>`,
		"gh":     `registry "gh" is a git repository; publish to it by tagging the repository at the commit holding crates/<name> as <name>-<version>`,
		"bucket": `registry "bucket" is an OSS bucket; upload the crate to crates/<name> in it`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recordedPush{}
			o := &cratePublishOptions{dir: publishFixtureDir(t), registry: name, push: rec.push}
			err := o.run(context.Background(), cli, &bytes.Buffer{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), want)
			assert.Zero(t, rec.calls)
		})
	}
}
