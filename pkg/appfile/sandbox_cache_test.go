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
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/sources"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// A sandboxed render (vela mcp's plan tools) resolves untrusted input, so it
// must neither be served what real reconciles cached nor write the cache,
// even when a store was injected.
func TestSandboxedRenderNeitherReadsNorWritesTheSourceCache(t *testing.T) {
	cached := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "k", Namespace: sources.CacheNamespace()}, Data: map[string][]byte{"data": []byte(`{"region":"eu"}`)}}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(cached).Build()
	for name, injected := range map[string]velaprocess.SourceCacheStore{"no store injected": nil, "a store injected": sources.NewSecretSourceCacheStore(cli)} {
		t.Run(name, func(t *testing.T) {
			af := &Appfile{Name: "app", Namespace: "team-a", KubeClient: cli, SourceCacheStore: injected, Context: velacuex.WithSandbox(context.Background())}
			for _, store := range []velaprocess.SourceCacheStore{GenerateContextDataFromAppFile(af, "app").SourceCacheStore, sourceCacheStoreFor(af)} {
				got, err := store.Read(context.Background(), "k", time.Hour)
				require.NoError(t, err)
				require.False(t, got.Found, "a sandboxed render is not served the shared cache")
				require.NoError(t, store.Write(context.Background(), "planted", "probe", map[string]interface{}{"x": "y"}, velaprocess.SourceCacheWriteMeta{}))
				err = cli.Get(context.Background(), client.ObjectKey{Namespace: sources.CacheNamespace(), Name: "planted"}, &corev1.Secret{})
				require.Error(t, err, "a sandboxed render writes no cache Secret")
			}
		})
	}
}
