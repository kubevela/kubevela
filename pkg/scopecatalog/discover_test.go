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

package scopecatalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func crd(kind, plural string, scope apiextensionsv1.ResourceScope) *apiextensionsv1.CustomResourceDefinition {
	preserve := true
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: plural + ".example.com"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "example.com",
			Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: kind, Plural: plural, ListKind: kind + "List", Singular: plural[:len(plural)-1]},
			Scope: scope,
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name: "v1", Served: true, Storage: true,
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
					Type: "object", XPreserveUnknownFields: &preserve,
				}},
			}},
		},
	}
}

func TestDiscovererReadsTheClusterAndItsCRDs(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("needs envtest: set KUBEBUILDER_ASSETS")
	}
	env := &envtest.Environment{CRDInstallOptions: envtest.CRDInstallOptions{CRDs: []*apiextensionsv1.CustomResourceDefinition{
		crd("Widget", "widgets", apiextensionsv1.NamespaceScoped),
		crd("Gadget", "gadgets", apiextensionsv1.ClusterScoped),
	}}}
	cfg, err := env.Start()
	require.NoError(t, err)
	defer func() { _ = env.Stop() }()

	kinds, err := NewDiscoverer(cfg)(context.Background(), "local")
	require.NoError(t, err)

	w := kinds[schema.GroupKind{Group: "example.com", Kind: "Widget"}]
	require.True(t, w.Namespaced)
	require.NotEmpty(t, w.CRDUID, "a custom kind records its CRD's uid")
	g, ok := kinds[schema.GroupKind{Group: "example.com", Kind: "Gadget"}]
	require.True(t, ok)
	require.False(t, g.Namespaced)
	require.NotEqual(t, w.CRDUID, g.CRDUID)

	cm := kinds[schema.GroupKind{Kind: "ConfigMap"}]
	require.True(t, cm.Namespaced)
	require.Empty(t, cm.CRDUID, "a built-in kind has no CRD")
	ns, ok := kinds[schema.GroupKind{Kind: "Namespace"}]
	require.True(t, ok)
	require.False(t, ns.Namespaced)
	_, ok = kinds[schema.GroupKind{Group: "apps", Kind: "Scale"}]
	require.False(t, ok, "a subresource (deployments/scale) is not a kind")
}

// Discovery of a cluster that does not answer gives up after discoveryTimeout.
func TestDiscoveryIsBounded(t *testing.T) {
	prev := discoveryTimeout
	discoveryTimeout = 200 * time.Millisecond
	t.Cleanup(func() { discoveryTimeout = prev })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })

	for _, timeout := range []time.Duration{0, -time.Second, time.Hour} {
		start := time.Now()
		_, err := NewDiscoverer(&rest.Config{Host: srv.URL, Timeout: timeout})(context.Background(), "local")
		require.Error(t, err, timeout)
		require.Less(t, time.Since(start), 5*time.Second, timeout)
	}
}
