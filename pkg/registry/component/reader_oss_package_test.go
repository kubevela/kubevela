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

package component

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ossBucket serves an OSS listing of files and their contents.
func ossBucket(t *testing.T, files map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("max-keys") {
			var b strings.Builder
			b.WriteString("<ListBucketResult>")
			for name, content := range files {
				fmt.Fprintf(&b, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", name, len(content))
			}
			b.WriteString("</ListBucketResult>")
			_, _ = w.Write([]byte(b.String()))
			return
		}
		content, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(content))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestOSSReaderFindsPackagesByTheirFile(t *testing.T) {
	endpoint := ossBucket(t, map[string]string{
		"crates/widget/_crate.cue":      "crate: \"widget\"\n",
		"crates/widget/v1/_version.cue": "apiVersion: \"v1\"\n",
		"crates/kit/module.yaml":        "metadata: {name: kit}\n",
		"crates/old/metadata.yaml":      "name: old\n",
	})

	reader, err := NewAsyncReader(endpoint, "", "", "crates", "", OSSType, WithPackageFile("_crate.cue"))
	require.NoError(t, err)
	metas, err := reader.ListAddonMeta()
	require.NoError(t, err)
	assert.Equal(t, []string{"widget"}, keys(metas))
	assert.Len(t, metas["widget"].Items, 2)

	reader, err = NewAsyncReader(endpoint, "", "", "crates", "", OSSType)
	require.NoError(t, err)
	metas, err = reader.ListAddonMeta()
	require.NoError(t, err)
	assert.Equal(t, []string{"old"}, keys(metas), "an addon is still found by its metadata.yaml")
}

func keys(m map[string]SourceMeta) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
