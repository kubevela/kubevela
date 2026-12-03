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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// chartArchive is a gzipped tar of files, each path under the chart's directory.
func chartArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

// A package that enabling would refuse for its metadata is refused when it is
// only planned, too.
func TestLoadInstallPackageRefusesAnInvalidPackage(t *testing.T) {
	archive := chartArchive(t, map[string]string{
		"baz/Chart.yaml":    "apiVersion: v2\nname: baz\nversion: 1.0.0\n",
		"baz/metadata.yaml": "name: baz\n",
		"baz/template.cue":  "output: {}\n",
	})
	var url string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasSuffix(req.URL.Path, "index.yaml"):
			_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  baz:\n  - name: baz\n    version: 1.0.0\n    urls:\n    - " + url + "/baz-1.0.0.tgz\n"))
		case strings.HasSuffix(req.URL.Path, "baz-1.0.0.tgz"):
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, req)
		}
	}))
	defer s.Close()
	url = s.URL

	_, err := LoadInstallPackage(context.Background(), fake.NewClientBuilder().Build(), Registry{Name: "invalid", Helm: &HelmSource{URL: s.URL}}, nil, "baz", "1.0.0")
	require.ErrorContains(t, err, "must define the version")
}
