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

package appfile

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

func referredSecret(t *testing.T, value string) *unstructured.Unstructured {
	t.Helper()
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]interface{}{"name": "db-config", "namespace": "vela-system"},
		"data":       map[string]interface{}{"password": base64.StdEncoding.EncodeToString([]byte(value))},
	}}
}

func refObjectsRevisionAppfile(t *testing.T, labels map[string]string, recorded *unstructured.Unstructured) *Appfile {
	t.Helper()
	props, err := json.Marshal(v1alpha1.RefObjectsComponentSpec{Objects: []v1alpha1.ObjectReferrer{{
		ObjectTypeIdentifier: v1alpha1.ObjectTypeIdentifier{Resource: "secret"},
		ObjectSelector:       v1alpha1.ObjectSelector{Name: "db-config", Namespace: "vela-system"},
	}}})
	require.NoError(t, err)
	raw, err := json.Marshal(recorded)
	require.NoError(t, err)
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "distribute-db-config", Namespace: "vela-system", Labels: labels},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
			Name: "distribute-db-config", Type: v1alpha1.RefObjectsComponentType, Properties: &runtime.RawExtension{Raw: props},
		}}},
	}
	af := newAppFile(app)
	af.Components = app.Spec.Components
	af.AppRevision = &v1beta1.ApplicationRevision{Spec: v1beta1.ApplicationRevisionSpec{
		ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
			ReferredObjects: []common.ReferredObject{{RawExtension: runtime.RawExtension{Raw: raw}}},
		},
	}}
	return af
}

func liveSecretParser(t *testing.T, value string) *Parser {
	t.Helper()
	live := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "db-config", Namespace: "vela-system"},
		Data:       map[string][]byte{"password": []byte(value)},
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).WithRESTMapper(mapper).WithObjects(live).Build()
	return NewApplicationParser(cli)
}

func secretData(t *testing.T, objs []*unstructured.Unstructured) string {
	t.Helper()
	require.Len(t, objs, 1)
	encoded, _, err := unstructured.NestedString(objs[0].Object, "data", "password")
	require.NoError(t, err)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	return string(decoded)
}

// A config distribution's revision records its Secret without data, so replaying it reads
// the Secret again.
func TestDistributionRevisionReadsReferredSecretLive(t *testing.T) {
	stub := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]interface{}{"name": "db-config", "namespace": "vela-system"},
	}}
	af := refObjectsRevisionAppfile(t, map[string]string{types.LabelConfigCatalog: types.CatalogConfigDistribution}, stub)
	p := liveSecretParser(t, "current")
	require.NoError(t, p.parseReferredObjectsFromRevision(context.Background(), af))
	require.Equal(t, "current", secretData(t, af.ReferredObjects))
}

// Any other Application replays the objects its revision recorded, so a rollback restores
// what that revision deployed.
func TestOrdinaryRevisionReplaysRecordedReferredObjects(t *testing.T) {
	af := refObjectsRevisionAppfile(t, nil, referredSecret(t, "as-recorded"))
	p := liveSecretParser(t, "current")
	require.NoError(t, p.parseReferredObjectsFromRevision(context.Background(), af))
	require.Equal(t, "as-recorded", secretData(t, af.ReferredObjects))
}

// The live read of a distribution's referred objects runs under the caller's context, so a
// cancelled reconcile stops it.
func TestDistributionRevisionReadsUnderCallersContext(t *testing.T) {
	stub := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]interface{}{"name": "db-config", "namespace": "vela-system"},
	}}
	af := refObjectsRevisionAppfile(t, map[string]string{types.LabelConfigCatalog: types.CatalogConfigDistribution}, stub)
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).WithRESTMapper(mapper).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := NewApplicationParser(cli).parseReferredObjectsFromRevision(ctx, af)
	require.ErrorIs(t, err, context.Canceled)
}

// A distribution's revision records a referred Secret by kind, name and namespace only, and
// any other referred object in full; another Application's records everything as it is.
func TestReferredObjectsForRevision(t *testing.T) {
	r := require.New(t)
	configMap := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]interface{}{"name": "settings", "namespace": "default"},
		"data":     map[string]interface{}{"key": "value"},
	}}
	objs := []*unstructured.Unstructured{referredSecret(t, "s3cr3t"), configMap}
	distribution := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Labels: map[string]string{types.LabelConfigCatalog: types.CatalogConfigDistribution},
	}}

	recorded := ReferredObjectsForRevision(distribution, objs)
	r.Len(recorded, 2)
	r.Equal(objs[0].GroupVersionKind(), recorded[0].GroupVersionKind())
	r.Equal(objs[0].GetNamespace(), recorded[0].GetNamespace())
	r.Equal(objs[0].GetName(), recorded[0].GetName())
	r.NotContains(recorded[0].Object, "data")
	r.Same(configMap, recorded[1])

	ordinary := &v1beta1.Application{}
	r.Equal(objs, ReferredObjectsForRevision(ordinary, objs))
	r.False(ReadsReferredObjectsLive(nil))
	r.Equal(objs, ReferredObjectsForRevision(nil, objs))
}
