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
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

func distributeConfig(t *testing.T, cli client.Client) *v1beta1.Application {
	t.Helper()
	r := require.New(t)
	fac := NewConfigFactory(cli)
	r.NoError(fac.CreateOrUpdateDistribution(context.Background(), "default", "distribute-db-config", &CreateDistributionSpec{
		Configs: []*NamespacedName{{Name: "db-config", Namespace: "default"}},
		Targets: []*ClusterTarget{{ClusterName: "local", Namespace: "target"}},
	}))
	app := &v1beta1.Application{}
	r.NoError(cli.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "distribute-db-config"}, app))
	return app
}

func TestDistributionIsAppliedOnce(t *testing.T) {
	r := require.New(t)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, cli)

	var found bool
	for _, p := range app.Spec.Policies {
		if p.Type != v1alpha1.ApplyOncePolicyType {
			continue
		}
		found = true
		r.NotNil(p.Properties)
		spec := v1alpha1.ApplyOncePolicySpec{}
		r.NoError(json.Unmarshal(p.Properties.Raw, &spec))
		r.True(spec.Enable)
		r.Nil(spec.Rules, "rules would switch the tracker back to recording full manifests")
	}
	r.True(found, "the distribution carries no apply-once policy")
}

func TestDistributionTrackerHoldsNoSecretData(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, cli)

	const value = "s3cr3t-db-password"
	secret := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]interface{}{"name": "db-config", "namespace": "target"},
		"data":       map[string]interface{}{"password": base64.StdEncoding.EncodeToString([]byte(value))},
	}}
	keeper, err := appkeeper.New(ctx, cli, app)
	r.NoError(err)
	r.NoError(keeper.Dispatch(ctx, []*unstructured.Unstructured{secret}, nil))

	rts := &v1beta1.ResourceTrackerList{}
	r.NoError(cli.List(ctx, rts))
	r.NotEmpty(rts.Items)
	raw, err := json.Marshal(rts)
	r.NoError(err)
	r.NotContains(string(raw), base64.StdEncoding.EncodeToString([]byte(value)))
	r.NotContains(string(raw), value)
}

// The distribution records the version of the Secret of each config it copied, so the Config
// controller publishes it again only when that Secret is written after that.
func TestDistributionRecordsConfigVersions(t *testing.T) {
	r := require.New(t)
	cfg := &configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{Name: "db-config", Namespace: "default", Generation: 3}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db-config", Namespace: "default"}}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(cfg, secret).Build()
	r.NoError(cli.Get(context.Background(), client.ObjectKeyFromObject(secret), secret))
	app := distributeConfig(t, cli)

	versions := map[string]string{}
	r.NoError(json.Unmarshal([]byte(app.Annotations["config.oam.dev/distributed-versions"]), &versions))
	r.Equal(map[string]string{"default/db-config": secret.ResourceVersion}, versions)
}

// Distributing again replaces the record, so a version the Config controller wrote for a
// Secret that is gone does not outlive it.
func TestDistributionReplacesRecordedVersions(t *testing.T) {
	r := require.New(t)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, cli)
	app.Annotations["config.oam.dev/distributed-versions"] = `{"default/db-config":"stale"}`
	r.NoError(cli.Update(context.Background(), app))

	app = distributeConfig(t, cli)
	r.NotContains(app.Annotations["config.oam.dev/distributed-versions"], "stale")
}

// A record that is JSON null reads as empty, and can be written to.
func TestDistributedVersionsOfNullRecord(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"config.oam.dev/distributed-versions": "null"}}}
	versions := DistributedVersions(app)
	require.NotNil(t, versions)
	versions["default/db-config"] = "1"
}
