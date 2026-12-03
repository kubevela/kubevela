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


package registriestest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewServer(t *testing.T) {
	base := "http://" + NewServer(t, "guest", "guest")

	get := func(t *testing.T, path string, set func(*http.Request)) *http.Response {
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		require.NoError(t, err)
		set(req)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}

	t.Run("the registry asks for a bearer token", func(t *testing.T) {
		res := get(t, "/v2/", func(*http.Request) {})
		assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
		assert.Contains(t, res.Header.Get("WWW-Authenticate"), `Bearer realm="`+base+`/token"`)
	})

	t.Run("the right credentials get a token the registry takes", func(t *testing.T) {
		res := get(t, "/token", func(r *http.Request) { r.SetBasicAuth("guest", "guest") })
		require.Equal(t, http.StatusOK, res.StatusCode)
		var body struct{ Token string }
		require.NoError(t, json.NewDecoder(res.Body).Decode(&body))
		assert.Equal(t, http.StatusOK, get(t, "/v2/", func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+body.Token)
		}).StatusCode)
	})

	t.Run("wrong or missing credentials get no token", func(t *testing.T) {
		assert.Equal(t, http.StatusUnauthorized, get(t, "/token", func(r *http.Request) { r.SetBasicAuth("foo", "bar") }).StatusCode)
		assert.Equal(t, http.StatusUnauthorized, get(t, "/token", func(*http.Request) {}).StatusCode)
	})
}
