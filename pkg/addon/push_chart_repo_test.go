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

package addon

import (
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/registry/component"
)

func TestPushChartRepositoryUploadsToChartMuseum(t *testing.T) {
	var uploaded, filename, user string
	var forced bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/charts", r.URL.Path)
		user, _, _ = r.BasicAuth()
		forced = r.URL.Query().Has("force")
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		require.NoError(t, err)
		part, err := multipart.NewReader(r.Body, params["boundary"]).NextPart()
		require.NoError(t, err)
		filename = part.FileName()
		body, _ := io.ReadAll(part)
		uploaded = string(body)
		if uploaded == "taken" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"file already exists"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	reg := Registry{Name: "museum", Helm: &HelmSource{URL: srv.URL, Username: "robot", Password: "pw"}}.AddedTo(component.AddonRegistries)

	require.NoError(t, PushChartRepository(context.Background(), reg, "s3", "1.0.0", []byte("archive"), true))
	assert.Equal(t, "archive", uploaded)
	assert.Equal(t, "s3-1.0.0.tgz", filename)
	assert.Equal(t, "robot", user)
	assert.True(t, forced)

	err := PushChartRepository(context.Background(), reg, "s3", "1.0.0", []byte("taken"), false)
	require.Error(t, err)
	assert.Equal(t, "409: file already exists", err.Error())

	err = PushChartRepository(context.Background(), Registry{Name: "ecr", Helm: &HelmSource{URL: "oci://x.example.com/c"}}, "s3", "1.0.0", nil, false)
	require.Error(t, err)
	assert.Equal(t, `registry "ecr" is not a Helm chart repository`, err.Error())
}

// A registry stored with the cm:// scheme is uploaded to over HTTPS, as vela addon push does.
func TestPushChartRepositoryUploadsToChartMuseumOverHTTPS(t *testing.T) {
	uploaded := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		uploaded = true
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	reg := Registry{Name: "museum", Helm: &HelmSource{URL: strings.Replace(srv.URL, "https://", "cm://", 1), InsecureSkipTLS: true}}.AddedTo(component.AddonRegistries)
	require.NoError(t, PushChartRepository(context.Background(), reg, "s3", "1.0.0", []byte("archive"), false))
	assert.True(t, uploaded)
}
