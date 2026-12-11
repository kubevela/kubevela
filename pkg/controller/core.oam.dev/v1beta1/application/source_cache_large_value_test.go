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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/sources"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// largeValueTemplate is the shipped http-get definition, cut to what the test needs: the body
// parsed as JSON, a 5 minute storageTTL and use-stale. It declares no schema, so its entries
// name no ConfigTemplate (which the SourceDefinition controller would create).
const largeValueTemplate = `
import (
	"encoding/json"
	"vela/http"
)
storage: {storageTTL: "5m", onStaleFailure: "use-stale"}
$internal: {key: "large-\(parameter.size)", keyInputs: []}
parameter: {url: string, size: string}
_res: http.#Get & {$params: url: parameter.url}
errs: [if _res.$returns.statusCode != 200 {"GET \(parameter.url) returned \(_res.$returns.statusCode)"}]
output: {
	statusCode: _res.$returns.statusCode
	content:    json.Unmarshal(_res.$returns.body)
}
`

// jsonOfAtLeast is a structured JSON document of at least n bytes.
func jsonOfAtLeast(n int) []byte {
	var items []map[string]interface{}
	for i := 0; ; i++ {
		items = append(items, map[string]interface{}{"name": fmt.Sprintf("item-%d", i), "value": i, "description": strings.Repeat("d", 40)})
		if i%50 == 0 {
			b, _ := json.Marshal(map[string]interface{}{"items": items})
			if len(b) >= n {
				return b
			}
		}
	}
}

// Values of 300 and 700 KiB, as in the review: each is fetched once across five renders and
// persisted, and once its entry is stale and the source is down, the stale value is served.
// With the per-entry cap at 256 KiB neither was persisted, so every render past the in-memory
// window fetched it again and a source outage failed the Application.
//
// The in-memory cache is sized so neither value fits it (an entry may take an eighth of it),
// which is the case of a value too large for memory and of renders more than 30s apart: every
// render after the first is served from the persistent store.
func TestLargeSourceValuesArePersistedAndServedStale(t *testing.T) {
	freshSourceCacheLedger(t)
	sources.SetSharedSourceCacheMaxBytes(12 << 20)
	t.Cleanup(func() { sources.SetSharedSourceCacheMaxBytes(0) })

	for _, kib := range []int{300, 700} {
		t.Run(fmt.Sprintf("%dKiB", kib), func(t *testing.T) {
			r := require.New(t)
			body := jsonOfAtLeast(kib << 10)
			var gets atomic.Int64
			var down atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				gets.Add(1)
				if down.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer srv.Close()

			cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
			store := sources.NewLRUSourceCacheStore(newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-a"))
			render := func() (interface{}, map[string]sources.SourceResolutionStatus, error) {
				engine, err := sources.NewSourceEngine(sources.SourceEngineOptions{
					Surface:   sources.SurfaceComponent,
					Context:   map[string]interface{}{"namespace": "tenant-a", "appName": "app", "name": "web"},
					Bindings:  map[string]map[string]interface{}{"big": {"url": srv.URL + "/v", "size": fmt.Sprintf("%d", kib)}},
					Types:     map[string]string{"big": "large"},
					Templates: map[string]string{"large": largeValueTemplate},
					Store:     store,
				})
				r.NoError(err)
				res, err := engine.Resolve(context.Background(), map[string]interface{}{"first": "$(source.big.content.items[0].name)"})
				return res.Properties, res.Statuses, err
			}

			for i := 0; i < 5; i++ {
				out, _, err := render()
				r.NoError(err, "render %d", i)
				r.Equal("item-0", out.(map[string]interface{})["first"])
			}
			r.Equal(int64(1), gets.Load(), "one fetch across five renders")

			// The entry goes stale and the source goes down: the stale value is served.
			var entries corev1.SecretList
			r.NoError(cli.List(context.Background(), &entries))
			r.Len(entries.Items, 1, "the value is persisted")
			secret := entries.Items[0]
			r.Greater(len(secret.Data["input-properties"]), maxPersistedSourceEntryBytesBefore)
			secret.Annotations[sourceCacheSyncAtKey] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
			r.NoError(cli.Update(context.Background(), &secret))
			down.Store(true)

			out, statuses, err := render()
			r.NoError(err, "use-stale serves the stored value while the source is down")
			r.Equal("item-0", out.(map[string]interface{})["first"])
			r.Equal(int64(2), gets.Load(), "the stale entry was refreshed once")
			r.Contains(statuses["big"].Message, "stale")
		})
	}
}

// maxPersistedSourceEntryBytesBefore is the per-entry cap the review found too low.
const maxPersistedSourceEntryBytesBefore = 256 << 10
