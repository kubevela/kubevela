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
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// Once an addon's workflow succeeds its definitions become available, each
// whose workload kind is now served; one naming a kind still missing stays
// pending and says why.
func TestReleasePendingDefinitions(t *testing.T) {
	pending := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace,
			Labels: map[string]string{oam.LabelAddonPending: "addon-crossplane"}}
	}
	served := &v1beta1.ComponentDefinition{ObjectMeta: pending("xbucket"), Spec: v1beta1.ComponentDefinitionSpec{
		Workload: common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "example.io/v1", Kind: "XBucket"}}}}
	missing := &v1beta1.ComponentDefinition{ObjectMeta: pending("xqueue"), Spec: v1beta1.ComponentDefinitionSpec{
		Workload: common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "example.io/v1", Kind: "XQueue"}}}}
	step := &v1beta1.WorkflowStepDefinition{ObjectMeta: pending("wait-ready")}
	other := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "route", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelAddonPending: "addon-envoy-gateway"}}}

	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "example.io", Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Group: "example.io", Version: "v1", Kind: "XBucket"}, meta.RESTScopeRoot)
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).WithRESTMapper(mapper).WithObjects(served, missing, step, other).Build()

	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-crossplane", Namespace: oam.SystemDefinitionNamespace}}
	require.NoError(t, releasePendingDefinitions(context.Background(), cli, app))

	get := func(obj client.Object, name string) client.Object {
		require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: oam.SystemDefinitionNamespace, Name: name}, obj))
		return obj
	}
	require.Empty(t, get(&v1beta1.ComponentDefinition{}, "xbucket").GetLabels()[oam.LabelAddonPending])
	require.Empty(t, get(&v1beta1.WorkflowStepDefinition{}, "wait-ready").GetLabels()[oam.LabelAddonPending])
	q := get(&v1beta1.ComponentDefinition{}, "xqueue")
	require.Equal(t, "addon-crossplane", q.GetLabels()[oam.LabelAddonPending])
	require.Equal(t, "workload kind XQueue.example.io/v1 is not served", q.GetAnnotations()[oam.AnnotationAddonPendingReason])
	require.Equal(t, "addon-envoy-gateway", get(&v1beta1.TraitDefinition{}, "route").GetLabels()[oam.LabelAddonPending], "another addon's are left alone")

	// a later success, once the kind is served, releases it and clears the reason
	mapper.Add(schema.GroupVersionKind{Group: "example.io", Version: "v1", Kind: "XQueue"}, meta.RESTScopeRoot)
	require.NoError(t, releasePendingDefinitions(context.Background(), cli, app))
	q = get(&v1beta1.ComponentDefinition{}, "xqueue")
	require.Empty(t, q.GetLabels()[oam.LabelAddonPending])
	require.Empty(t, q.GetAnnotations()[oam.AnnotationAddonPendingReason])

	require.NoError(t, releasePendingDefinitions(context.Background(), cli,
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-envoy-gateway", Namespace: "team-a"}}))
	require.Equal(t, "addon-envoy-gateway", get(&v1beta1.TraitDefinition{}, "route").GetLabels()[oam.LabelAddonPending],
		"only an addon Application in the system namespace releases")
}

// A definition an addon's own workflow applies is never pending, but one
// naming a kind still not served after that workflow succeeds says why.
func TestAnAddonWorkflowsDefinitionNamingAnUnservedKindSaysWhy(t *testing.T) {
	applied := func(name, kind string) *v1beta1.ComponentDefinition {
		return &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace, Labels: map[string]string{
				oam.LabelAppName: "addon-crossplane", oam.LabelAppNamespace: oam.SystemDefinitionNamespace,
			}},
			Spec: v1beta1.ComponentDefinitionSpec{Workload: common.WorkloadTypeDescriptor{
				Definition: common.WorkloadGVK{APIVersion: "example.io/v1", Kind: kind}}},
		}
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "example.io", Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Group: "example.io", Version: "v1", Kind: "XBucket"}, meta.RESTScopeRoot)
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).WithRESTMapper(mapper).
		WithObjects(applied("xbucket", "XBucket"), applied("xqueue", "XQueue")).Build()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-crossplane", Namespace: oam.SystemDefinitionNamespace}}
	require.NoError(t, releasePendingDefinitions(context.Background(), cli, app))

	get := func(name string) *v1beta1.ComponentDefinition {
		cd := &v1beta1.ComponentDefinition{}
		require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: oam.SystemDefinitionNamespace, Name: name}, cd))
		return cd
	}
	require.Empty(t, get("xbucket").Annotations[oam.AnnotationAddonPendingReason])
	require.Equal(t, "workload kind XQueue.example.io/v1 is not served", get("xqueue").Annotations[oam.AnnotationAddonPendingReason])

	mapper.Add(schema.GroupVersionKind{Group: "example.io", Version: "v1", Kind: "XQueue"}, meta.RESTScopeRoot)
	require.NoError(t, releasePendingDefinitions(context.Background(), cli, app))
	require.Empty(t, get("xqueue").Annotations[oam.AnnotationAddonPendingReason])
}

// The version an addon's upgrade rules compare is recorded as installed
// only once the addon's workflow succeeds.
func TestRecordInstalledVersion(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-crossplane", Namespace: oam.SystemDefinitionNamespace,
		Annotations: map[string]string{oam.AnnotationAddonPlan: `{"addon":"crossplane","version":"3.0.0","upgradeVersion":"1.20.3"}`}}}
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(app).Build()
	require.NoError(t, recordInstalledVersion(context.Background(), cli, app))
	got := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(app), got))
	require.Equal(t, "1.20.3", got.Annotations[oam.AnnotationAddonInstalledVersion])
	require.Empty(t, app.Annotations[oam.AnnotationAddonInstalledVersion], "the reconcile's copy is left as read")

	other := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a",
		Annotations: map[string]string{oam.AnnotationAddonPlan: `{"upgradeVersion":"1.0.0"}`}}}
	require.NoError(t, recordInstalledVersion(context.Background(), cli, other), "not an addon's Application: untouched, so no write")
}
