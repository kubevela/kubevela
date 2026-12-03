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

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// crateMember is an installed definition of line v1 of crate aws-s3.
func crateMember(name string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{velatypes.LabelDefinitionCrate: "aws-s3", velatypes.LabelDefinitionCrateAPIVersion: "v1"}}}
}

// failListOf fails listing the definitions of kind and passes every other list through.
func failListOf(kind string) interceptor.Funcs {
	return interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if u, ok := list.(*unstructured.UnstructuredList); ok && u.GetKind() == kind+"List" {
			return errURBoom
		}
		return c.List(ctx, list, opts...)
	}}
}

// Each reference to the crate counts as an installed, used member of its
// line, a pinned revision included; references to other crates, or not in
// the <crate>/<line>/<name> form, do not.
func TestReferencedInstalledCrate(t *testing.T) {
	got, err := ReferencedInstalledCrate([]string{"aws-s3/v1/bucket", "aws-s3/v2/queue@v3", "aws-gcs/v1/bucket", "aws-s3-bucket"})(context.Background(), "aws-s3")
	require.NoError(t, err)
	assert.Equal(t, []crate.Installed{{Line: "v1", Member: "bucket", Used: true}, {Line: "v2", Member: "queue", Used: true}}, got)
}

// HubInstalledCrate reads through the shared client as it is at the call.
func TestHubInstalledCrateReadsTheSharedClient(t *testing.T) {
	prev := singleton.KubeClient.Get()
	t.Cleanup(func() { singleton.KubeClient.Set(prev) })
	read := HubInstalledCrate()
	singleton.KubeClient.Set(urClient(interceptor.Funcs{}, crateMember("aws-s3-v1-bucket")))
	got, err := read(context.Background(), "aws-s3")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "v1", got[0].Line)
	assert.False(t, got[0].Used)
}

// A cluster without a definition kind's CRD has none of that kind to read.
func TestClusterInstalledCrateSkipsAKindTheClusterDoesNotServe(t *testing.T) {
	noSources := interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if u, ok := list.(*unstructured.UnstructuredList); ok && u.GetKind() == "SourceDefinitionList" {
			return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: v1beta1.Group, Kind: "SourceDefinition"}}
		}
		return c.List(ctx, list, opts...)
	}}
	got, err := ClusterInstalledCrate(urClient(noSources, crateMember("aws-s3-v1-bucket")))(context.Background(), "aws-s3")
	require.NoError(t, err)
	assert.Len(t, got, 1)
}

// A read that fails names what it was reading.
func TestClusterInstalledCrateFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("listing a definition kind", func(t *testing.T) {
		_, err := ClusterInstalledCrate(urClient(failListOf("TraitDefinition")))(ctx, "aws-s3")
		require.ErrorIs(t, err, errURBoom)
		assert.Contains(t, err.Error(), "list the TraitDefinitions of crate aws-s3")
	})
	t.Run("listing the Applications", func(t *testing.T) {
		_, err := ClusterInstalledCrate(urClient(interceptor.Funcs{List: urFailApplicationList}, crateMember("aws-s3-v1-bucket")))(ctx, "aws-s3")
		require.ErrorIs(t, err, errURBoom)
	})
	t.Run("reading the crate Application", func(t *testing.T) {
		failApp := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key == (types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: "crate-aws-s3"}) {
				return errURBoom
			}
			return c.Get(ctx, key, obj, opts...)
		}}
		_, err := ClusterInstalledCrate(urClient(failApp, crateMember("aws-s3-v1-bucket")))(ctx, "aws-s3")
		require.ErrorIs(t, err, errURBoom)
		assert.Contains(t, err.Error(), "read the crate Application of crate aws-s3")
	})
}

// ClusterCrateUsage fails when either read fails, and reports nothing for a
// line none of whose definitions count.
func TestClusterCrateUsageReads(t *testing.T) {
	ctx := context.Background()
	all := func(string, string) bool { return true }
	_, _, err := ClusterCrateUsage(urClient(failListOf("ComponentDefinition")))(ctx, "aws-s3", "v1", all)
	require.ErrorIs(t, err, errURBoom)

	_, _, err = ClusterCrateUsage(urClient(interceptor.Funcs{List: urFailApplicationList}, crateMember("aws-s3-v1-bucket")))(ctx, "aws-s3", "v1", all)
	require.ErrorIs(t, err, errURBoom)

	inUse, by, err := ClusterCrateUsage(urClient(interceptor.Funcs{List: urFailApplicationList}, crateMember("aws-s3-v1-bucket")))(ctx, "aws-s3", "v1",
		func(string, string) bool { return false })
	require.NoError(t, err, "with no definition counted, the Applications are never read")
	assert.False(t, inUse)
	assert.Empty(t, by)
}

// A deprecated-by value that is not semver never comes first, whichever side
// it is on.
func TestDeprecatedBeforeIgnoresAVersionThatIsNotSemver(t *testing.T) {
	assert.False(t, deprecatedBefore("addon:x@latest", "addon:x@1.0.0"))
	assert.False(t, deprecatedBefore("addon:x@1.0.0", "addon:x@latest"))
	assert.True(t, deprecatedBefore("addon:x@1.0.0", "addon:x@1.1.0"))
}

// The kept crate definitions fail when either read fails.
func TestKeptCrateDefinitionsReads(t *testing.T) {
	ctx := context.Background()
	plan := &Plan{Crates: map[string]CratePlan{"aws-s3": {DeprecatedLines: map[string]string{"v1": "addon:x@2.0.0"}}}}
	users := func() (map[string][]types.NamespacedName, error) { return nil, nil }
	_, err := keptCrateDefinitions(ctx, urClient(failListOf("ComponentDefinition")), plan, users)
	require.ErrorIs(t, err, errURBoom)

	_, err = keptCrateDefinitions(ctx, urClient(interceptor.Funcs{}, crateMember("aws-s3-v1-bucket")), plan,
		func() (map[string][]types.NamespacedName, error) { return nil, errURBoom })
	require.ErrorIs(t, err, errURBoom)

	got, err := keptCrateDefinitions(ctx, urClient(interceptor.Funcs{}, crateMember("aws-s3-v1-bucket")), nil, users)
	require.NoError(t, err)
	assert.Empty(t, got, "no plan keeps nothing")
}

// A usage read that fails stops the upgrade, for a deselected line and for a
// deselected member alike.
func TestKeepCrateLinesUsedFailsWhenUsageCannotBeRead(t *testing.T) {
	failing := func(context.Context, string, string, func(string, string) bool) (bool, string, error) {
		return false, "", errURBoom
	}
	require.ErrorIs(t, KeepCrateLinesUsed(context.Background(), inlineTwoLinePackage(t), failing), errURBoom)
	require.ErrorIs(t, KeepCrateLinesUsed(context.Background(), inlineTwoMemberPackage(t), failing), errURBoom)
}
