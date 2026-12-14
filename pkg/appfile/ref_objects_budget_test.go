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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	utilscommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

func refObjectsComponent(t *testing.T, name string, urls ...string) common.ApplicationComponent {
	t.Helper()
	raw, err := json.Marshal(v1alpha1.RefObjectsComponentSpec{URLs: urls})
	require.NoError(t, err)
	return common.ApplicationComponent{Name: name, Type: v1alpha1.RefObjectsComponentType, Properties: &runtime.RawExtension{Raw: raw}}
}

func refObjectsAppfile(comps ...common.ApplicationComponent) *Appfile {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
	app.Spec.Components = comps
	return &Appfile{app: app, Components: comps}
}

// A URL named more than once in an Application, in one component or across components, is
// fetched once; the objects it holds are referred to as before.
func TestParseReferredObjectsFetchesEachURLOnce(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: b\n"))
	}))
	defer srv.Close()
	p := &Parser{client: fake.NewClientBuilder().Build()}
	af := refObjectsAppfile(refObjectsComponent(t, "one", srv.URL, srv.URL), refObjectsComponent(t, "two", srv.URL))
	require.NoError(t, p.parseReferredObjects(context.Background(), af))
	require.Equal(t, int64(1), hits.Load())
	require.Len(t, af.ReferredObjects, 2)
	require.Equal(t, "a", af.ReferredObjects[0].GetName())
	require.Equal(t, "b", af.ReferredObjects[1].GetName())
}

// Distinct URLs whose bodies together pass the per-Application budget are refused, though each is
// under the per-URL cap.
func TestParseReferredObjectsBoundsAllURLsTogether(t *testing.T) {
	var urls []string
	for i := 0; i < 3; i++ {
		head := fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-%d\ndata:\n  blob: ", i)
		body := head + strings.Repeat("a", 6<<20) + "\n"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		defer srv.Close()
		urls = append(urls, srv.URL)
	}
	p := &Parser{client: fake.NewClientBuilder().Build()}
	af := refObjectsAppfile(refObjectsComponent(t, "one", urls[0]), refObjectsComponent(t, "two", urls[1], urls[2]))
	err := p.parseReferredObjects(context.Background(), af)
	require.ErrorContains(t, err, fmt.Sprintf("%d bytes", utilscommon.MaxRefObjectsBytesPerApplication))
	require.ErrorContains(t, err, urls[2])
}
