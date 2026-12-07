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

package common

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

// GetPodMetrics is called for every pod on every refresh. It must not
// modify the caller's rest.Config (it used to add one more WrapTransport
// layer per call), and it must reuse one client and its connections
// instead of dialling the API server each time.
func TestGetPodMetrics_ReusesClientAndLeavesConfigAlone(t *testing.T) {
	var conns int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"metrics.k8s.io/v1beta1","kind":"PodMetrics","metadata":{"name":"p","namespace":"default"},"containers":[]}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			atomic.AddInt32(&conns, 1)
		}
	}
	srv.Start()
	defer srv.Close()

	conf := &rest.Config{Host: srv.URL}
	for i := 0; i < 5; i++ {
		m, err := GetPodMetrics(context.Background(), conf, "p", "default", "local")
		require.NoError(t, err)
		assert.Equal(t, "p", m.Name)
	}
	assert.Nil(t, conf.WrapTransport, "caller's config must not be modified")
	assert.Equal(t, int32(1), atomic.LoadInt32(&conns), "connections should be reused across calls")
}
