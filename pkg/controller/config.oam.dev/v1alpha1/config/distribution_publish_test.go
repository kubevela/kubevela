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
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// The publish paths below run against a fake client, for what the envtest specs cannot make the
// API server do: refuse a read or a write.

func publishScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(s))
	require.NoError(t, v1beta1.AddToScheme(s))
	return s
}

// publishedDistribution is a distribution of default/db, recording versions, with policies.
func publishedDistribution(spec string, versions string, policies ...v1beta1.AppPolicy) *v1beta1.Application {
	annotations := map[string]string{
		apitypes.AnnotationConfigDistributionSpec: spec,
		oam.AnnotationPublishVersion:              "initial",
	}
	if versions != "" {
		annotations[apitypes.AnnotationConfigDistributedVersions] = versions
	}
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{
			Name: "distribute-db", Namespace: "default",
			Labels:      map[string]string{apitypes.LabelConfigCatalog: apitypes.CatalogConfigDistribution},
			Annotations: annotations,
		},
		Spec: v1beta1.ApplicationSpec{Policies: policies},
	}
}

const dbSpec = `{"configs":[{"name":"db","namespace":"default"}]}`

var dbConfig = &configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "default"}}

func applyOnce() v1beta1.AppPolicy {
	return v1beta1.AppPolicy{Name: "apply-once", Type: v1alpha1.ApplyOncePolicyType, Properties: &runtime.RawExtension{Raw: []byte(`{"enable":true}`)}}
}

func TestPublishDistributionsReportsAFailedList(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(publishScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			return errors.New("denied")
		},
	}).Build()
	r := &Reconciler{Client: cli}
	require.ErrorContains(t, r.publishDistributions(context.Background(), dbConfig, "7"), "failed to list config distributions")
}

// A distribution whose spec does not parse is skipped, not failed on, so the others still publish.
func TestPublishDistributionsSkipsAnUnreadableSpec(t *testing.T) {
	r := require.New(t)
	app := publishedDistribution(`{"configs":`, "")
	cli := fake.NewClientBuilder().WithScheme(publishScheme(t)).WithObjects(app).Build()
	rec := &Reconciler{Client: cli}

	r.NoError(rec.publishDistributions(context.Background(), dbConfig, "7"))
	got := &v1beta1.Application{}
	r.NoError(cli.Get(context.Background(), client.ObjectKeyFromObject(app), got))
	r.Equal("initial", got.Annotations[oam.AnnotationPublishVersion])
}

func TestPublishDistributionsReportsAFailedPublish(t *testing.T) {
	app := publishedDistribution(dbSpec, "")
	cli := fake.NewClientBuilder().WithScheme(publishScheme(t)).WithObjects(app).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			return errors.New("denied")
		},
	}).Build()
	rec := &Reconciler{Client: cli}
	require.ErrorContains(t, rec.publishDistributions(context.Background(), dbConfig, "7"), "failed to publish config distribution default/distribute-db")
}

func TestPublishDistributionReadErrors(t *testing.T) {
	r := require.New(t)
	key := client.ObjectKey{Namespace: "default", Name: "distribute-db"}
	failing := func(err error) *Reconciler {
		return &Reconciler{Client: fake.NewClientBuilder().WithScheme(publishScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				return err
			},
		}).Build()}
	}
	r.ErrorContains(failing(errors.New("denied")).publishDistribution(context.Background(), key, "default/db", "7"), "denied")
	gone := apierrors.NewNotFound(v1beta1.SchemeGroupVersion.WithResource("applications").GroupResource(), key.Name)
	r.NoError(failing(gone).publishDistribution(context.Background(), key, "default/db", "7"), "a distribution deleted meanwhile has nothing to publish")
}

// A distribution read again at the current version and applying once is not written, even if
// the list it was found in was older.
func TestPublishDistributionLeavesACurrentDistribution(t *testing.T) {
	r := require.New(t)
	app := publishedDistribution(dbSpec, `{"default/db":"7"}`, applyOnce())
	cli := fake.NewClientBuilder().WithScheme(publishScheme(t)).WithObjects(app).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			return errors.New("written")
		},
	}).Build()
	r.NoError((&Reconciler{Client: cli}).publishDistribution(context.Background(), client.ObjectKeyFromObject(app), "default/db", "7"))
}

// A distribution with no annotations left gets the record, a publish version and apply-once.
func TestPublishDistributionWithoutAnnotations(t *testing.T) {
	r := require.New(t)
	app := publishedDistribution(dbSpec, "")
	app.Annotations = nil
	cli := fake.NewClientBuilder().WithScheme(publishScheme(t)).WithObjects(app).Build()

	r.NoError((&Reconciler{Client: cli}).publishDistribution(context.Background(), client.ObjectKeyFromObject(app), "default/db", "7"))
	got := &v1beta1.Application{}
	r.NoError(cli.Get(context.Background(), client.ObjectKeyFromObject(app), got))
	r.Equal(map[string]string{"default/db": "7"}, legacyconfig.DistributedVersions(got))
	r.NotEmpty(got.Annotations[oam.AnnotationPublishVersion])
	r.True(legacyconfig.AppliesOnce(got))
}

// A policy of another type named apply-once stops the publish rather than being overwritten.
func TestPublishDistributionRefusesAPolicyNameClash(t *testing.T) {
	r := require.New(t)
	app := publishedDistribution(dbSpec, "", v1beta1.AppPolicy{Name: "apply-once", Type: v1alpha1.TopologyPolicyType, Properties: &runtime.RawExtension{Raw: []byte(`{}`)}})
	cli := fake.NewClientBuilder().WithScheme(publishScheme(t)).WithObjects(app).Build()

	r.ErrorContains((&Reconciler{Client: cli}).publishDistribution(context.Background(), client.ObjectKeyFromObject(app), "default/db", "7"), "named apply-once")
	got := &v1beta1.Application{}
	r.NoError(cli.Get(context.Background(), client.ObjectKeyFromObject(app), got))
	r.Equal("initial", got.Annotations[oam.AnnotationPublishVersion])
}
