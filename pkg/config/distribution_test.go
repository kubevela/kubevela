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
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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

// Removing a copy is left to whoever made the distribution: garbage collection releases its
// copies rather than deleting them.
func TestDistributionReleasesItsCopies(t *testing.T) {
	r := require.New(t)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, cli)

	var found bool
	for _, p := range app.Spec.Policies {
		if p.Type != v1alpha1.GarbageCollectPolicyType {
			continue
		}
		found = true
		spec := v1alpha1.GarbageCollectPolicySpec{}
		r.NoError(json.Unmarshal(p.Properties.Raw, &spec))
		r.Len(spec.Rules, 1)
		r.Equal([]string{"distribute-db-config"}, spec.Rules[0].Selector.CompNames)
		r.NotNil(spec.Rules[0].Propagation)
		r.Equal(v1alpha1.GarbageCollectPropagation(v1alpha1.GarbageCollectPropagationOrphan), *spec.Rules[0].Propagation)
		r.NotEqual(v1alpha1.GarbageCollectStrategyNever, spec.Rules[0].Strategy,
			"never records the copies in the root tracker, where every later version finds them already deployed")
	}
	r.True(found, "the distribution carries no garbage-collect policy")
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

// A target dropped from the distribution keeps its copy, released.
func TestDistributionKeepsTheCopyOfADroppedTarget(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	distribute := func(generation int64, version string, namespaces ...string) *v1beta1.Application {
		spec := &CreateDistributionSpec{Configs: []*NamespacedName{{Name: "db-config", Namespace: "default"}}}
		var copies []*unstructured.Unstructured
		for _, ns := range namespaces {
			spec.Targets = append(spec.Targets, &ClusterTarget{ClusterName: "local", Namespace: ns})
			copies = append(copies, distributedCopy(ns, "v"))
		}
		r.NoError(NewConfigFactory(cli).CreateOrUpdateDistribution(ctx, "default", "distribute-db-config", spec))
		app := &v1beta1.Application{}
		r.NoError(cli.Get(ctx, client.ObjectKey{Namespace: "default", Name: "distribute-db-config"}, app))
		// Each distribution is a new generation under a new publish version, as on a cluster.
		app.Generation = generation
		app.Annotations[oam.AnnotationPublishVersion] = version
		keeper, err := appkeeper.New(ctx, cli, app)
		r.NoError(err)
		r.NoError(keeper.Dispatch(ctx, copies, nil))
		_, _, err = keeper.GarbageCollect(ctx)
		r.NoError(err)
		return app
	}

	distribute(1, "config-1", "kept", "dropped")
	r.True(copyExists(t, cli, "dropped"))
	distribute(2, "config-2", "kept")

	r.True(copyExists(t, cli, "kept"))
	r.True(copyExists(t, cli, "dropped"), "the dropped target's copy was collected")
	dropped := &corev1.Secret{}
	r.NoError(cli.Get(ctx, client.ObjectKey{Namespace: "dropped", Name: "db-config"}, dropped))
	r.Empty(dropped.Labels[oam.LabelOwnerName], "the dropped target's copy was not released")
}

// Deleting the distribution keeps every copy it made.
func TestDistributionDeletedKeepsItsCopies(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, cli)
	app.Generation = 1

	keeper, err := appkeeper.New(ctx, cli, app)
	r.NoError(err)
	r.NoError(keeper.Dispatch(ctx, []*unstructured.Unstructured{distributedCopy("target", "v")}, nil))

	now := metav1.Now()
	app.DeletionTimestamp = &now
	// The controller collects again until the trackers are gone; a few passes are plenty.
	var finished bool
	for pass := 0; pass < 3 && !finished; pass++ {
		keeper, err = appkeeper.New(ctx, cli, app)
		r.NoError(err)
		finished, _, err = keeper.GarbageCollect(ctx)
		r.NoError(err)
	}
	r.True(finished, "the distribution's trackers were never released")

	r.True(copyExists(t, cli, "target"), "deleting the distribution collected its copy")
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

// distributedByAnnotation names the distribution that made a copy; the copy inherits it from
// the distribution's annotations.
const distributedByAnnotation = "config.oam.dev/distributed-by"

// copyOf is the copy distribution app renders into target, carrying what it inherits from app.
func copyOf(app *v1beta1.Application, value string) *unstructured.Unstructured {
	u := distributedCopy("target", value)
	labels := u.GetLabels()
	labels[oam.LabelAppComponent] = app.Name
	u.SetLabels(labels)
	if by, ok := app.Annotations[distributedByAnnotation]; ok {
		u.SetAnnotations(map[string]string{distributedByAnnotation: by})
	}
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

// A copy a deleted distribution left behind is taken over by the next distribution of the same
// Config to the same target: updated in place, and owned by the new one.
func TestDistributionAdoptsTheCopyOfADeletedOne(t *testing.T) {
	for _, orphan := range []bool{false, true} {
		t.Run(fmt.Sprintf("orphan finalizer %v", orphan), func(t *testing.T) {
			r := require.New(t)
			ctx := context.Background()
			cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()

			first := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
			r.NoError(dispatchCopy(ctx, first, cli, copyOf(first, "before")))
			// The fake client assigns no UID; with one seeded, a copy deleted and created again
			// reads as a different object.
			seeded := targetCopy(t, cli)
			seeded.UID = "copy-uid-1"
			r.NoError(cli.Update(ctx, seeded))
			deleteDistribution(ctx, t, cli, first, orphan)
			left := targetCopy(t, cli)
			r.Equal(types2.UID("copy-uid-1"), left.UID)
			r.Empty(left.Labels[oam.LabelOwnerName], "the copy was not released")

			second := distributionAt(t, cli, "distribute-db-config", "uid-2", 1, "config-2")
			r.NoError(dispatchCopy(ctx, second, cli, copyOf(second, "after")))

			got := targetCopy(t, cli)
			r.Equal(left.UID, got.UID, "the copy was replaced, not updated in place")
			r.Equal("after", string(got.Data["password"]))
			r.Equal(second.Name, got.Labels[oam.LabelOwnerName])
			r.Equal(second.Namespace, got.Labels[oam.LabelOwnerNamespace])
		})
	}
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

// A distribution names itself on its copies, as namespace/name, so a released copy can be told
// apart from one a same-named distribution in another namespace made.
func TestDistributionNamesItselfOnItsCopies(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributeConfig(t, cli)
	require.Equal(t, "default/distribute-db-config", app.Annotations[distributedByAnnotation])
}

// A same-named distribution in another namespace does not take over a copy another one released.
func TestDistributionRefusesACopyFromAnotherNamespace(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()

	first := distributionIn(t, cli, "default", "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, first, cli, copyOf(first, "default's")))
	deleteDistribution(ctx, t, cli, first, false)

	other := distributionIn(t, cli, "team", "distribute-db-config", "uid-2", 1, "config-2")
	err := dispatchCopy(ctx, other, cli, copyOf(other, "team's"))
	r.ErrorContains(err, "exists but not managed by any application")
	r.Equal("default's", string(targetCopy(t, cli).Data["password"]))
}

// A copy that a Kubernetes owner reference ties to something else is never taken over.
func TestDistributionRefusesAnOwnerReferencedCopy(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()

	first := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, first, cli, copyOf(first, "before")))
	deleteDistribution(ctx, t, cli, first, false)
	left := targetCopy(t, cli)
	left.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "holder", UID: "holder-uid"}}
	r.NoError(cli.Update(ctx, left))

	second := distributionAt(t, cli, "distribute-db-config", "uid-2", 1, "config-2")
	err := dispatchCopy(ctx, second, cli, copyOf(second, "after"))
	r.ErrorContains(err, "exists but not managed by any application")
	r.Equal("before", string(targetCopy(t, cli).Data["password"]))
}

// recallOf recalls app the way vela config distribute --recall does.
func recallOf(t *testing.T, cli client.Client, app *v1beta1.Application) error {
	t.Helper()
	return NewConfigFactory(cli).DeleteDistribution(context.Background(), app.Namespace, app.Name)
}

// Recalling a distribution deletes the copies it still owns: it is the manual removal.
func TestRecallDeletesTheCopiesItOwns(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, app, cli, copyOf(app, "v")))

	r.NoError(recallOf(t, cli, app))
	r.False(copyExists(t, cli, "target"), "recall left the copy")
	r.True(apierrors.IsNotFound(cli.Get(ctx, client.ObjectKeyFromObject(app), &v1beta1.Application{})))
}

// A copy already released, but still marked as this distribution's, is deleted by its recall too:
// garbage collection can release it before the recall reaches it.
func TestRecallDeletesItsReleasedCopy(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, app, cli, copyOf(app, "v")))
	released := targetCopy(t, cli)
	for _, key := range []string{oam.LabelOwnerKind, oam.LabelOwnerName, oam.LabelOwnerNamespace} {
		delete(released.Labels, key)
	}
	delete(released.Annotations, oam.AnnotationAppSharedBy)
	r.NoError(cli.Update(ctx, released))

	r.NoError(recallOf(t, cli, app))
	r.False(copyExists(t, cli, "target"), "recall left the released copy")
}

// Recall never deletes a Secret of the copy's name that this distribution did not make.
func TestRecallLeavesAnUnrelatedSecret(t *testing.T) {
	r := require.New(t)
	unrelated := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "db-config", Namespace: "target", Labels: map[string]string{"team": "payments"}},
		Data:       map[string][]byte{"password": []byte("theirs")},
	}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(unrelated).Build()
	app := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")

	r.NoError(recallOf(t, cli, app))
	r.Equal("theirs", string(targetCopy(t, cli).Data["password"]))
}

// Recall leaves a copy another distribution owns, or shares with this one.
func TestRecallLeavesACopyAnotherDistributionUses(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	owner := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, owner, cli, copyOf(owner, "owner")))
	sharer := distributionAt(t, cli, "distribute-db-config-again", "uid-2", 1, "config-2")
	r.NoError(dispatchCopy(ctx, sharer, cli, copyOf(sharer, "sharer")))

	r.NoError(recallOf(t, cli, sharer))
	r.True(copyExists(t, cli, "target"), "the sharer's recall deleted the owner's copy")
	r.NoError(recallOf(t, cli, owner))
	r.True(copyExists(t, cli, "target"), "the owner's recall deleted a copy the sharer still listed")
}

// A recall that cannot read its targets leaves the distribution in place, for a retry.
func TestRecallKeepsADistributionWhoseTargetsCannotBeRead(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	app := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, app, cli, copyOf(app, "v")))
	stored := &v1beta1.Application{}
	r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(app), stored))
	stored.Annotations[types.AnnotationConfigDistributionSpec] = "{"
	r.NoError(cli.Update(ctx, stored))

	r.Error(recallOf(t, cli, app))
	r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(app), &v1beta1.Application{}), "the distribution was deleted")
	r.True(copyExists(t, cli, "target"))
}

// A recall that fails on a target leaves the distribution in place, so its copies are not stranded.
func TestRecallKeepsTheDistributionWhenATargetFails(t *testing.T) {
	r := require.New(t)
	ctx := context.Background()
	unreachable := errors.New("cluster unreachable")
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*corev1.Secret); ok {
				return unreachable
			}
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()
	app := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
	r.NoError(dispatchCopy(ctx, app, cli, copyOf(app, "v")))

	r.ErrorIs(recallOf(t, cli, app), unreachable)
	r.NoError(cli.Get(ctx, client.ObjectKeyFromObject(app), &v1beta1.Application{}), "the distribution was deleted")
	r.True(copyExists(t, cli, "target"))
}

// Recall knows its own entry in shared-by however it is written; any other owner's keeps the copy.
func TestRecallReadsItsOwnSharerEntry(t *testing.T) {
	for sharedBy, deleted := range map[string]bool{
		"default/distribute-db-config":             true,
		"Application/default/distribute-db-config": true,
		"distribute-db-config":                     true,
		"Component/default/distribute-db-config":   false,
		"Application/default/someone-else":         false,
	} {
		t.Run(sharedBy, func(t *testing.T) {
			r := require.New(t)
			ctx := context.Background()
			cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
			app := distributionAt(t, cli, "distribute-db-config", "uid-1", 1, "config-1")
			r.NoError(dispatchCopy(ctx, app, cli, copyOf(app, "v")))
			copied := targetCopy(t, cli)
			copied.Annotations[oam.AnnotationAppSharedBy] = sharedBy
			r.NoError(cli.Update(ctx, copied))

			r.NoError(recallOf(t, cli, app))
			r.Equal(!deleted, copyExists(t, cli, "target"))
		})
	}
}
