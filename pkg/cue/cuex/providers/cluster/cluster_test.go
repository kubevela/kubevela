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

package cluster

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/oam-dev/cluster-gateway/pkg/apis/cluster/v1alpha1"
	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

func TestMain(m *testing.M) {
	singleton.KubeClient.Set(fake.NewClientBuilder().Build())
	m.Run()
}

func joined(name, alias, region string) client.Object {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vela-system", Annotations: map[string]string{v1alpha1.AnnotationClusterAlias: alias},
			Labels: map[string]string{"region": region, clustercommon.LabelKeyClusterCredentialType: "ServiceAccountToken",
				clustercommon.LabelKeyClusterEndpointType: "Const"}},
		Data: map[string][]byte{"endpoint": []byte("https://10.0.0.9:6443"), "token": []byte("s3cr3t")},
	}
}

func serve(t *testing.T) {
	t.Helper()
	old := singleton.KubeClient.Get()
	singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		// The real client drops the namespace for a cluster-scoped type; the fake looks in it.
		Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*clusterv1.ManagedCluster); ok {
				key.Namespace = ""
			}
			return cli.Get(ctx, key, obj, opts...)
		},
	}).WithObjects(
		joined("us-1", "", "us"), joined("eu-2", "", "eu"), joined("eu-1", "Dublin", "eu"),
		&clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "ocm-1", Labels: map[string]string{"region": "ap"}},
			Spec: clusterv1.ManagedClusterSpec{ManagedClusterClientConfigs: []clusterv1.ClientConfig{{URL: "https://10.0.0.10"}}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "not-a-cluster", Namespace: "vela-system", Labels: map[string]string{"region": "eu"}}},
	).Build())
	t.Cleanup(func() { singleton.KubeClient.Set(old) })
}

func as(namespace string) context.Context {
	return renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
		renderscope.DefinitionRef{Kind: "SourceDefinition", Name: "fleet", Namespace: namespace})
}

func run(ctx context.Context, src string) (cue.Value, error) {
	v, err := cuex.NewCompilerWithInternalPackages(Package).CompileString(ctx, "import \"vela/cluster\"\n"+src)
	if err != nil {
		return v, err
	}
	return v, v.Validate(cue.Concrete(true))
}

func decode[T any](t *testing.T, v cue.Value) T {
	t.Helper()
	var out T
	require.NoError(t, v.LookupPath(cue.ParsePath("r.$returns")).Decode(&out))
	return out
}

func names(l ListResult) []string {
	out := []string{}
	for _, c := range l.Clusters {
		out = append(out, c.Name)
	}
	return out
}

func TestList(t *testing.T) {
	serve(t)
	v, err := run(as("vela-system"), `r: cluster.#List & {$params: {}}`)
	require.NoError(t, err)
	l := decode[ListResult](t, v)
	require.Equal(t, []string{"local", "eu-1", "eu-2", "ocm-1", "us-1"}, names(l))
	require.Equal(t, Cluster{Name: "eu-1", Alias: "Dublin", Labels: map[string]string{"region": "eu"}, Accepted: true}, l.Clusters[1])
	require.False(t, l.Clusters[3].Accepted, "an OCM cluster the hub has not accepted")
	raw, err := v.LookupPath(cue.ParsePath("r.$returns")).MarshalJSON()
	require.NoError(t, err)
	for _, kept := range []string{"10.0.0", "s3cr3t", "ServiceAccountToken", "Const"} {
		require.NotContains(t, string(raw), kept)
	}

	v, err = run(as("vela-system"), `r: cluster.#List & {$params: labels: region: "eu"}`)
	require.NoError(t, err)
	require.Equal(t, []string{"eu-1", "eu-2"}, names(decode[ListResult](t, v)))

	v, err = run(as("vela-system"), `r: cluster.#List & {$params: labels: {region: "eu", tier: "gold"}}`)
	require.NoError(t, err)
	require.Empty(t, decode[ListResult](t, v).Clusters, "every label must match")
}

func TestGet(t *testing.T) {
	serve(t)
	for name, found := range map[string]bool{"eu-1": true, "local": true, "ocm-1": true, "gone": false} {
		v, err := run(as("vela-system"), `r: cluster.#Get & {$params: name: "`+name+`"}`)
		require.NoError(t, err, name)
		got := decode[GetResult](t, v)
		require.Equal(t, found, got.Found, name)
		require.Equal(t, name, got.Name)
	}
	_, err := run(as("vela-system"), `r: cluster.#Get & {$params: name: ""}`)
	require.ErrorContains(t, err, "name is required")
}

func TestOnlyPlatformDefinitionsMayCall(t *testing.T) {
	serve(t)
	for _, call := range []string{`#List & {$params: {}}`, `#Get & {$params: name: "eu-1"}`} {
		_, err := run(as("team-a"), "r: cluster."+call)
		require.ErrorContains(t, err, "SourceDefinition fleet (namespace team-a) may not call vela/cluster", call)
	}
}

func TestResultsAreChargedToTheReadBudget(t *testing.T) {
	serve(t)
	ctx := readbudget.WithReserver(as("vela-system"), func(_ context.Context, n int64) error {
		require.Positive(t, n)
		return context.DeadlineExceeded
	})
	for _, call := range []string{`#List & {$params: {}}`, `#Get & {$params: name: "eu-1"}`} {
		_, err := run(ctx, "r: cluster."+call)
		require.ErrorContains(t, err, context.DeadlineExceeded.Error(), call)
	}
}

func TestListRefusesMoreThanTheMost(t *testing.T) {
	serve(t)
	old := maxListItems
	maxListItems = 2
	t.Cleanup(func() { maxListItems = old })
	_, err := run(as("vela-system"), `r: cluster.#List & {$params: {}}`)
	require.ErrorContains(t, err, "more than 2 clusters match")
	_, err = run(as("vela-system"), `r: cluster.#List & {$params: labels: region: "eu"}`)
	require.NoError(t, err, "only what matches counts")
}
