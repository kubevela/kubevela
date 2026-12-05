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
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	types2 "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	"github.com/oam-dev/kubevela/pkg/oam"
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

// distributedCopy is the copy of db-config the distribution renders into namespace ns.
func distributedCopy(ns, value string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name": "db-config", "namespace": ns,
			"labels": map[string]interface{}{
				oam.LabelAppComponent:    "distribute-db-config",
				types.LabelConfigCatalog: types.CatalogConfigDistribution,
				types.LabelConfigType:    "db",
			},
		},
		"data": map[string]interface{}{"password": base64.StdEncoding.EncodeToString([]byte(value))},
	}}
}

func copyExists(t *testing.T, cli client.Client, ns string) bool {
	t.Helper()
	err := cli.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "db-config"}, &corev1.Secret{})
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

// A distribution leaves garbage collection to KubeVela's default: a copy goes when its target is
// dropped or the distribution is deleted, unless the distribution is deleted with the orphan
// finalizer.
func TestDistributionCarriesNoGarbageCollectPolicy(t *testing.T) {
	r := require.New(t)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, cli)
	for _, p := range app.Spec.Policies {
		r.NotEqual(v1alpha1.GarbageCollectPolicyType, p.Type, "policy %s", p.Name)
	}
}

// Each version of a distribution applies its copies again: a copy recorded where the next
// version finds it already deployed is never rewritten with the Config's current value.
func TestDistributionReappliesItsCopiesOnEachVersion(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()

	first := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, first, cli, copyOf(first, "before")))

	next := distributionAt(t, cli, "distribute-db-config", "uid-1", 2, "config-2")
	keeper, err := appkeeper.New(ctx, cli, next)
	r.NoError(err)
	r.False(keeper.ContainsResources([]*unstructured.Unstructured{copyOf(next, "after")}),
		"the next version reads its copy as deployed, so its deploy step skips it")
	r.NoError(keeper.Dispatch(ctx, []*unstructured.Unstructured{copyOf(next, "after")}, nil))
	r.Equal("after", string(targetCopy(t, cli).Data["password"]))
}

// A copy is recorded as metadata only, whichever tracker holds it.
func TestDistributionTrackersHoldNoDataOfItsCopies(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, cli)

	const value = "s3cr3t-db-password"
	keeper, err := appkeeper.New(ctx, cli, app)
	r.NoError(err)
	r.NoError(keeper.Dispatch(ctx, []*unstructured.Unstructured{distributedCopy("target", value)}, nil))

	rts := &v1beta1.ResourceTrackerList{}
	r.NoError(cli.List(ctx, rts))
	var recorded int
	for _, rt := range rts.Items {
		recorded += len(rt.Spec.ManagedResources)
	}
	r.Equal(1, recorded)
	raw, err := json.Marshal(rts)
	r.NoError(err)
	r.NotContains(string(raw), base64.StdEncoding.EncodeToString([]byte(value)))
	r.NotContains(string(raw), value)
}

// distributeTo distributes db-config to namespaces as the next generation under version, and
// collects what the previous generation applied that this one does not.
func distributeTo(t *testing.T, cli client.Client, generation int64, version string, namespaces ...string) *v1beta1.Application {
	t.Helper()
	r := require.New(t)
	ctx := context.Background()
	spec := &CreateDistributionSpec{Configs: []*NamespacedName{{Name: "db-config", Namespace: "default"}}}
	var copies []*unstructured.Unstructured
	for _, ns := range namespaces {
		spec.Targets = append(spec.Targets, &ClusterTarget{ClusterName: "local", Namespace: ns})
		copies = append(copies, distributedCopy(ns, "v"))
	}
	r.NoError(NewConfigFactory(cli).CreateOrUpdateDistribution(ctx, "default", "distribute-db-config", spec))
	app := &v1beta1.Application{}
	r.NoError(cli.Get(ctx, client.ObjectKey{Namespace: "default", Name: "distribute-db-config"}, app))
	app.Generation = generation
	app.Annotations[oam.AnnotationPublishVersion] = version
	keeper, err := appkeeper.New(ctx, cli, app)
	r.NoError(err)
	r.NoError(keeper.Dispatch(ctx, copies, nil))
	_, _, err = keeper.GarbageCollect(ctx)
	r.NoError(err)
	return app
}

// A target dropped from the distribution loses its copy.
func TestDistributionDeletesTheCopyOfADroppedTarget(t *testing.T) {
	r := require.New(t)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	distributeTo(t, cli, 1, "config-1", "kept", "dropped")
	r.True(copyExists(t, cli, "dropped"))

	distributeTo(t, cli, 2, "config-2", "kept")
	r.True(copyExists(t, cli, "kept"))
	r.False(copyExists(t, cli, "dropped"), "the dropped target kept its copy")
}

// Deleting the distribution deletes every copy it made, including in a target dropped earlier
// whose copy is still recorded.
func TestDistributionDeletedDeletesItsCopies(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeTo(t, cli, 1, "config-1", "target")

	deleteDistribution(ctx, t, cli, app, false)
	r.False(copyExists(t, cli, "target"), "deleting the distribution kept its copy")
}

// Deleting the distribution with the orphan finalizer keeps its copies, released.
func TestDistributionOrphanedKeepsItsCopies(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeTo(t, cli, 1, "config-1", "target")

	deleteDistribution(ctx, t, cli, app, true)
	r.True(copyExists(t, cli, "target"), "the orphaned distribution deleted its copy")
	copied := targetCopy(t, cli)
	for _, owner := range []string{oam.LabelOwnerKind, oam.LabelOwnerNamespace, oam.LabelOwnerName} {
		r.Empty(copied.Labels[owner], "the kept copy still has %s", owner)
	}
}

// A copy kept on purpose is whoever kept it's: the next distribution of the same Config to that
// target refuses it, as it refuses any Secret it did not make.
func TestDistributionRefusesAKeptCopy(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	first := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, first, cli, copyOf(first, "kept")))
	deleteDistribution(ctx, t, cli, first, true)

	second := distributionAt(t, cli, "distribute-db-config", "uid-2", 1, "config-2")
	r.Error(dispatchCopy(ctx, second, cli, copyOf(second, "new")))
	r.Equal("kept", string(targetCopy(t, cli).Data["password"]))
}

// A Secret of the copy's name that no distribution made is still refused.
func TestDistributionRefusesAnUnrelatedSecret(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	unrelated := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "db-config", Namespace: "target", Labels: map[string]string{"team": "payments"}},
		Data:       map[string][]byte{"password": []byte("theirs")},
	}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(unrelated).Build()

	app := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	err := dispatchCopy(ctx, app, cli, copyOf(app, "ours"))
	r.ErrorContains(err, "exists but not managed by any application")
	r.Equal("theirs", string(targetCopy(t, cli).Data["password"]))
}

// A copy that another live distribution owns stays that distribution's: a second distribution of
// the same Config to the same target only joins it as a sharer.
func TestDistributionDoesNotTakeAnotherDistributionsCopy(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()

	owner := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, owner, cli, copyOf(owner, "owner")))
	other := distributionAt(t, cli, "distribute-db-config-again", "uid-2", 1, "config-2")
	r.NoError(dispatchCopy(ctx, other, cli, copyOf(other, "other")))

	got := targetCopy(t, cli)
	r.Equal(owner.Name, got.Labels[oam.LabelOwnerName])
	r.Equal("owner", string(got.Data["password"]))
	r.Equal("default/distribute-db-config,default/distribute-db-config-again", got.Annotations[oam.AnnotationAppSharedBy])
}

// distributionAt is the distribution of db-config to namespace target, as its controller sees it
// at a generation under a publish version.
func distributionAt(t *testing.T, cli client.Client, name string, uid types2.UID, generation int64, version string) *v1beta1.Application {
	t.Helper()
	return distributionIn(t, cli, "default", name, uid, generation, version)
}

// distributionIn is distributionAt for a distribution, and the db-config it copies, in namespace ns.
func distributionIn(t *testing.T, cli client.Client, ns, name string, uid types2.UID, generation int64, version string) *v1beta1.Application {
	t.Helper()
	r := require.New(t)
	r.NoError(NewConfigFactory(cli).CreateOrUpdateDistribution(context.Background(), ns, name, &CreateDistributionSpec{
		Configs: []*NamespacedName{{Name: "db-config", Namespace: ns}},
		Targets: []*ClusterTarget{{ClusterName: "local", Namespace: "target"}},
	}))
	app := &v1beta1.Application{}
	r.NoError(cli.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, app))
	app.UID, app.Generation = uid, generation
	app.Annotations[oam.AnnotationPublishVersion] = version
	return app
}

// copyOf is the copy distribution app renders into target, carrying app's annotations as
// every rendered object does.
func copyOf(app *v1beta1.Application, value string) *unstructured.Unstructured {
	u := distributedCopy("target", value)
	labels := u.GetLabels()
	labels[oam.LabelAppComponent] = app.Name
	u.SetLabels(labels)
	annotations := map[string]string{}
	for k, v := range app.Annotations {
		annotations[k] = v
	}
	u.SetAnnotations(annotations)
	return u
}

func dispatchCopy(ctx context.Context, app *v1beta1.Application, cli client.Client, copy *unstructured.Unstructured) error {
	keeper, err := appkeeper.New(ctx, cli, app)
	if err != nil {
		return err
	}
	return keeper.Dispatch(ctx, []*unstructured.Unstructured{copy}, nil)
}

// deleteDistribution collects a deleted distribution until its trackers are gone, as the
// controller does, with the orphan finalizer VelaUX adds when orphan is true.
func deleteDistribution(ctx context.Context, t *testing.T, cli client.Client, app *v1beta1.Application, orphan bool) {
	t.Helper()
	now := metav1.Now()
	app.DeletionTimestamp = &now
	if orphan {
		app.Finalizers = append(app.Finalizers, oam.FinalizerOrphanResource)
	}
	var finished bool
	for pass := 0; pass < 3 && !finished; pass++ {
		keeper, err := appkeeper.New(ctx, cli, app)
		require.NoError(t, err)
		finished, _, err = keeper.GarbageCollect(ctx)
		require.NoError(t, err)
	}
	require.True(t, finished, "the distribution's trackers were never released")
	require.NoError(t, cli.Delete(ctx, app))
}

func targetCopy(t *testing.T, cli client.Client) *corev1.Secret {
	t.Helper()
	got := &corev1.Secret{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: "target", Name: "db-config"}, got))
	return got
}

// Deleting a distribution keeping its copies deletes it with the orphan finalizer, so its
// garbage collection releases them.
func TestDeleteDistributionKeepingCopies(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeTo(t, cli, 1, "config-1", "target")

	r.NoError(DeleteDistributionKeepingCopies(ctx, cli, app.Namespace, app.Name))
	deleting := &v1beta1.Application{}
	r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(app), deleting))
	r.NotNil(deleting.DeletionTimestamp)
	r.Contains(deleting.Finalizers, oam.FinalizerOrphanResource)

	keeper, err := appkeeper.New(ctx, cli, deleting)
	r.NoError(err)
	_, _, err = keeper.GarbageCollect(ctx)
	r.NoError(err)
	r.True(copyExists(t, cli, "target"))
	r.Empty(targetCopy(t, cli).Labels[oam.LabelOwnerName])

	r.ErrorIs(DeleteDistributionKeepingCopies(ctx, cli, "default", "missing"), ErrNotFoundDistribution)
}

// The apply-once policy a distribution carries parses as enabled with no rules: what makes the
// tracker record its copies as metadata only.
func TestDistributionApplyOncePolicyParses(t *testing.T) {
	r := require.New(t)
	p := applyOncePolicy()
	r.Equal(`{"enable":true}`, string(p.Properties.Raw))
	spec := v1alpha1.ApplyOncePolicySpec{}
	r.NoError(json.Unmarshal(p.Properties.Raw, &spec))
	r.True(spec.Enable)
	r.Empty(spec.Rules)
}

// EnsureApplyOnce leaves a distribution with exactly the metadata-only apply-once policy, whatever
// apply-once policies it had: a disabled, malformed or rule-bearing one would record copies in full.
func TestEnsureApplyOnce(t *testing.T) {
	raw := func(s string) *runtime.RawExtension { return &runtime.RawExtension{Raw: []byte(s)} }
	topology := v1beta1.AppPolicy{Name: "local-target", Type: v1alpha1.TopologyPolicyType, Properties: raw(`{"clusters":["local"]}`)}
	for name, existing := range map[string][]v1beta1.AppPolicy{
		"none":          nil,
		"already set":   {{Name: "apply-once", Type: v1alpha1.ApplyOncePolicyType, Properties: raw(`{"enable":true}`)}},
		"other name":    {{Name: "once", Type: v1alpha1.ApplyOncePolicyType, Properties: raw(`{"enable":true}`)}},
		"disabled":      {{Name: "apply-once", Type: v1alpha1.ApplyOncePolicyType, Properties: raw(`{"enable":false}`)}},
		"no properties": {{Name: "apply-once", Type: v1alpha1.ApplyOncePolicyType}},
		"malformed":     {{Name: "apply-once", Type: v1alpha1.ApplyOncePolicyType, Properties: raw(`{"enable":`)}},
		"with rules": {{Name: "apply-once", Type: v1alpha1.ApplyOncePolicyType, Properties: raw(
			`{"enable":true,"rules":[{"selector":{"resourceTypes":["Secret"]},"strategy":{"path":["data"]}}]}`)}},
		"two of them": {
			{Name: "apply-once", Type: v1alpha1.ApplyOncePolicyType, Properties: raw(`{"enable":true}`)},
			{Name: "more", Type: v1alpha1.ApplyOncePolicyType, Properties: raw(`{"enable":false}`)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := require.New(t)
			app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Policies: append([]v1beta1.AppPolicy{topology}, existing...)}}
			r.NoError(EnsureApplyOnce(app))

			var applyOnce []v1beta1.AppPolicy
			for _, p := range app.Spec.Policies {
				if p.Type == v1alpha1.ApplyOncePolicyType {
					applyOnce = append(applyOnce, p)
				}
			}
			r.Len(applyOnce, 1)
			r.NotNil(applyOnce[0].Properties)
			spec := v1alpha1.ApplyOncePolicySpec{}
			r.NoError(json.Unmarshal(applyOnce[0].Properties.Raw, &spec))
			r.True(spec.Enable)
			r.Empty(spec.Rules)
			r.Equal(topology, app.Spec.Policies[0], "another policy was changed")
		})
	}
}

// A policy of another type named apply-once is refused, not overwritten.
func TestEnsureApplyOnceRefusesANameClash(t *testing.T) {
	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{Name: "apply-once", Type: v1alpha1.TopologyPolicyType}}}}
	require.Error(t, EnsureApplyOnce(app))
}

// A distribution's record reads as the versions it holds, and anything that is not a JSON
// object of strings reads as empty.
func TestDistributedVersions(t *testing.T) {
	withRecord := func(raw string) *v1beta1.Application {
		return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{types.AnnotationConfigDistributedVersions: raw}}}
	}
	r := require.New(t)
	r.Equal(map[string]string{"default/db": "7"}, DistributedVersions(withRecord(`{"default/db":"7"}`)))
	r.Empty(DistributedVersions(&v1beta1.Application{}))
	r.Empty(DistributedVersions(withRecord(`{"default/db":`)))
	r.Empty(DistributedVersions(withRecord(`["default/db"]`)))
}

// The Configs a distribution copies are keyed namespace/name, a Config listed without a
// namespace being in the distribution's own; a spec that does not parse is an error.
func TestDistributedConfigs(t *testing.T) {
	r := require.New(t)
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "distribute-db", Annotations: map[string]string{
		types.AnnotationConfigDistributionSpec: `{"configs":[{"name":"db"},null,{"name":"shared","namespace":"vela-system"}]}`,
	}}}
	keys, err := DistributedConfigs(app)
	r.NoError(err)
	r.Equal([]string{"team/db", "vela-system/shared"}, keys)

	app.Annotations[types.AnnotationConfigDistributionSpec] = `{"configs":`
	_, err = DistributedConfigs(app)
	r.ErrorContains(err, "team/distribute-db")
}

// A distribution records the version of each Config's Secret it can read now, in the
// distribution's namespace for a Config listed without one, and none for a Secret that is gone.
func TestDistributionVersionsReadsEachSecret(t *testing.T) {
	r := require.New(t)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "team", ResourceVersion: "42"}}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(secret).Build()
	stored := &corev1.Secret{}
	r.NoError(cli.Get(context.Background(), client.ObjectKeyFromObject(secret), stored))

	versions := distributionVersions(context.Background(), cli, "team", &CreateDistributionSpec{
		Configs: []*NamespacedName{{Name: "db"}, nil, {Name: "gone", Namespace: "team"}},
	})
	r.Equal(map[string]string{"team/db": DistributionVersion(stored)}, versions)
}

// Deleting a distribution keeping its copies reports what the API server refuses, and a
// distribution gone by the time it is deleted as not found.
func TestDeleteDistributionKeepingCopiesErrors(t *testing.T) {
	denied := errors.New("denied")
	gone := apierrors.NewNotFound(v1beta1.SchemeGroupVersion.WithResource("applications").GroupResource(), "distribute-db-config")
	for name, tc := range map[string]struct {
		funcs interceptor.Funcs
		want  error
	}{
		"read refused": {funcs: interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			return denied
		}}, want: denied},
		"finalizer refused": {funcs: interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			return denied
		}}, want: denied},
		"delete refused": {funcs: interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			return denied
		}}, want: denied},
		"gone before the delete": {funcs: interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			return gone
		}}, want: ErrNotFoundDistribution},
	} {
		t.Run(name, func(t *testing.T) {
			r := require.New(t)
			base := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
			app := distributeConfig(t, base)
			cli := interceptor.NewClient(base, tc.funcs)
			r.ErrorIs(DeleteDistributionKeepingCopies(context.Background(), cli, app.Namespace, app.Name), tc.want)
		})
	}
}

// A distribution that already has the orphan finalizer is deleted without being patched.
func TestDeleteDistributionKeepingCopiesWithTheFinalizerAlready(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	base := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, base)
	stored := &v1beta1.Application{}
	r.NoError(base.Get(ctx, client.ObjectKeyFromObject(app), stored))
	stored.Finalizers = append(stored.Finalizers, oam.FinalizerOrphanResource)
	r.NoError(base.Update(ctx, stored))
	cli := interceptor.NewClient(base, interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		return errors.New("patched")
	}})

	r.NoError(DeleteDistributionKeepingCopies(ctx, cli, app.Namespace, app.Name))
	r.NoError(base.Get(ctx, client.ObjectKeyFromObject(app), stored))
	r.NotNil(stored.DeletionTimestamp)
}
