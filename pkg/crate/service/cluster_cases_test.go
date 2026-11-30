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

package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/rest"

	velaversion "github.com/oam-dev/kubevela/version"
)

// cdVersionServer serves /version as an API server would, or fails it with status.
func cdVersionServer(t *testing.T, info version.Info, status int) *rest.Config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" || status != http.StatusOK {
			http.Error(w, "unavailable", status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(info)
	}))
	t.Cleanup(srv.Close)
	return &rest.Config{Host: srv.URL}
}

func TestClusterInfoReadsTheServerVersion(t *testing.T) {
	cfg := cdVersionServer(t, version.Info{Major: "1", Minor: "31+", GitVersion: "v1.31.4-eks"}, http.StatusOK)
	c, err := ClusterInfo(cfg)
	require.NoError(t, err)
	assert.Equal(t, 1, c.KubernetesVersion.Major)
	assert.Equal(t, 31, c.KubernetesVersion.Minor, "a managed cluster's minor suffix is dropped")
	assert.Equal(t, "v1.31.4-eks", c.KubernetesVersion.GitVersion)
	assert.Equal(t, velaversion.VelaVersion, c.VelaVersion)
}

func TestClusterInfoReportsAnUnreadableVersion(t *testing.T) {
	_, err := ClusterInfo(cdVersionServer(t, version.Info{}, http.StatusInternalServerError))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read the cluster version")
}

func TestClusterInfoReportsABadConfig(t *testing.T) {
	_, err := ClusterInfo(&rest.Config{Host: "https://127.0.0.1:1", TLSClientConfig: rest.TLSClientConfig{CertFile: "/nonexistent/cert.pem", KeyFile: "/nonexistent/key.pem"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read the cluster version")
}

func TestLeadingInt(t *testing.T) {
	for in, want := range map[string]int{"31": 31, "31+": 31, "": 0, "x": 0} {
		assert.Equal(t, want, leadingInt(in), in)
	}
}
