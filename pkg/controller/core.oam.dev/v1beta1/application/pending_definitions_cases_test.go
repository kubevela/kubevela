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

package application

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

var errCDWrite = errors.New("apiserver unavailable")

func cdAddonApp(name string) *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace}}
}

func cdPendingMeta(name, owner string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace, Labels: map[string]string{oam.LabelAddonPending: owner}}
}

// cdListSelects reports whether a List call selects on the label key.
func cdListSelects(opts []client.ListOption, key string) bool {
	lo := &client.ListOptions{}
	lo.ApplyOptions(opts)
	return lo.LabelSelector != nil && strings.Contains(lo.LabelSelector.String(), key)
}

func cdFakeClient(funcs interceptor.Funcs, objs ...client.Object) client.Client {
	return interceptor.NewClient(fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(objs...).Build(), funcs)
}

func TestReleasePendingDefinitionsReleasesEveryKind(t *testing.T) {
	cli := cdFakeClient(interceptor.Funcs{},
		&v1beta1.TraitDefinition{ObjectMeta: cdPendingMeta("route", "addon-gw")},
		&v1beta1.PolicyDefinition{ObjectMeta: cdPendingMeta("quota", "addon-gw")},
		&v1beta1.SourceDefinition{ObjectMeta: cdPendingMeta("inventory", "addon-gw")},
	)
	require.NoError(t, releasePendingDefinitions(context.Background(), cli, cdAddonApp("addon-gw")))
	for name, obj := range map[string]client.Object{"route": &v1beta1.TraitDefinition{}, "quota": &v1beta1.PolicyDefinition{}, "inventory": &v1beta1.SourceDefinition{}} {
		require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: oam.SystemDefinitionNamespace, Name: name}, obj))
		assert.Empty(t, obj.GetLabels()[oam.LabelAddonPending], name)
	}
}

func TestReleasePendingDefinitionsReportsAListFailure(t *testing.T) {
	cli := cdFakeClient(interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if cdListSelects(opts, oam.LabelAddonPending) {
			return errCDWrite
		}
		return c.List(ctx, list, opts...)
	}})
	err := releasePendingDefinitions(context.Background(), cli, cdAddonApp("addon-gw"))
	require.ErrorIs(t, err, errCDWrite)
	assert.Contains(t, err.Error(), "list pending definitions")
}

func TestReleasePendingDefinitionsReportsAFailureToListTheAddonsOwn(t *testing.T) {
	cli := cdFakeClient(interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if cdListSelects(opts, oam.LabelAppName) {
			return errCDWrite
		}
		return c.List(ctx, list, opts...)
	}})
	err := releasePendingDefinitions(context.Background(), cli, cdAddonApp("addon-gw"))
	require.ErrorIs(t, err, errCDWrite)
	assert.Contains(t, err.Error(), "list the addon's definitions")
}

func TestReleasePendingDefinitionsReportsAPatchFailure(t *testing.T) {
	failPatch := interceptor.Funcs{Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
		return errCDWrite
	}}

	cli := cdFakeClient(failPatch, &v1beta1.TraitDefinition{ObjectMeta: cdPendingMeta("route", "addon-gw")})
	err := releasePendingDefinitions(context.Background(), cli, cdAddonApp("addon-gw"))
	require.ErrorIs(t, err, errCDWrite)
	assert.Contains(t, err.Error(), "release definition route")

	applied := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "xqueue", Namespace: oam.SystemDefinitionNamespace, Labels: map[string]string{
			oam.LabelAppName: "addon-gw", oam.LabelAppNamespace: oam.SystemDefinitionNamespace,
		}},
		Spec: v1beta1.ComponentDefinitionSpec{Workload: common.WorkloadTypeDescriptor{
			Definition: common.WorkloadGVK{APIVersion: "example.io/v1", Kind: "XQueue"}}},
	}
	cli = cdFakeClient(failPatch, applied)
	err = releasePendingDefinitions(context.Background(), cli, cdAddonApp("addon-gw"))
	require.ErrorIs(t, err, errCDWrite)
	assert.Contains(t, err.Error(), "note definition xqueue")
}

func TestNoteUnservedWorkloadsIgnoresAnApplicationThatIsNotAnAddon(t *testing.T) {
	cli := cdFakeClient(interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
		return errCDWrite
	}})
	require.NoError(t, noteUnservedWorkloads(context.Background(), cli, cdAddonApp("shop")))
}

func TestUnservedWorkload(t *testing.T) {
	cli := cdFakeClient(interceptor.Funcs{})
	cd := func(apiVersion, kind string) *v1beta1.ComponentDefinition {
		return &v1beta1.ComponentDefinition{Spec: v1beta1.ComponentDefinitionSpec{Workload: common.WorkloadTypeDescriptor{
			Definition: common.WorkloadGVK{APIVersion: apiVersion, Kind: kind}}}}
	}
	assert.Empty(t, unservedWorkload(cli, cd("", "")), "a definition naming no workload kind waits on nothing")
	assert.Equal(t, `workload apiVersion "a/b/c" is invalid`, unservedWorkload(cli, cd("a/b/c", "Thing")))
}

func TestRecordInstalledVersionLeavesTheApplicationAlone(t *testing.T) {
	failPatch := interceptor.Funcs{Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
		return errCDWrite
	}}
	cli := cdFakeClient(failPatch)
	withPlan := func(plan string, extra map[string]string) *v1beta1.Application {
		app := cdAddonApp("addon-crossplane")
		app.Annotations = map[string]string{}
		if plan != "" {
			app.Annotations[oam.AnnotationAddonPlan] = plan
		}
		for k, v := range extra {
			app.Annotations[k] = v
		}
		return app
	}

	require.NoError(t, recordInstalledVersion(context.Background(), cli, withPlan("", nil)), "no plan, nothing to record")
	require.NoError(t, recordInstalledVersion(context.Background(), cli, withPlan(`{"version":"3.0.0"}`, nil)), "no upgrade version")
	require.NoError(t, recordInstalledVersion(context.Background(), cli,
		withPlan(`{"upgradeVersion":"1.20.3"}`, map[string]string{oam.AnnotationAddonInstalledVersion: "1.20.3"})), "already recorded")

	err := recordInstalledVersion(context.Background(), cli, withPlan("{not json", nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read annotation "+oam.AnnotationAddonPlan)
}
