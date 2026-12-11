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
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// throttleRequests makes the fake registry answer status (with the error code,
// if any) to every request whose path matches, and counts what reaches it.
func throttleRequests(f *fakeOCIRegistry, match func(path string) bool, status int, code string) *atomic.Int32 {
	seen := &atomic.Int32{}
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		if !match(r.URL.Path) {
			f.serve(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if code != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": code, "message": "slow down"}}})
		}
	})
	return seen
}

// A fetch that fails for an ordinary reason does not hold the host, whatever
// the crate name or tag says: the text of the error is the caller's own.
func TestAFailureNamingAThrottleWordDoesNotHoldTheHost(t *testing.T) {
	ctx := context.Background()
	reg := newFakeOCIRegistry(t, "charts/widget")
	reg.publish(t, "1.0.0", chartArchive(t, "widget", "1.0.0"), chartMeta("widget", "1.0.0"))
	host := reg.host()

	t.Run("a missing tag with a throttle word", func(t *testing.T) {
		_, err := PullOCIChartWithPlainHTTP(ctx, reg.repoRef()+":0.0.1-throttle", host, "", "")
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrRateLimit)
		assert.NoError(t, sourceRateLimit.blocked(host))
	})
	for _, name := range []string{"throttle", "toomanyrequests"} {
		t.Run("a repository named "+name, func(t *testing.T) {
			_, err := ListOCITagsWithPlainHTTP(ctx, host+"/charts/"+name, host, "", "")
			require.Error(t, err)
			assert.NotErrorIs(t, err, ErrRateLimit)
			assert.NoError(t, sourceRateLimit.blocked(host))
		})
	}
	t.Run("a reference that does not parse", func(t *testing.T) {
		_, err := PullOCIChartWithPlainHTTP(ctx, host+"/charts/x too many requests:1.0.0", host, "", "")
		require.Error(t, err)
		assert.False(t, IsOCIThrottledError(err))
		assert.NoError(t, sourceRateLimit.blocked(host))
	})
	t.Run("another crate on the host still fetches", func(t *testing.T) {
		_, err := PullOCIChartFiles(ctx, reg.registry(), "throttle", "")
		require.Error(t, err)
		files, err := PullOCIChartFiles(ctx, reg.registry(), "widget", "1.0.0")
		require.NoError(t, err)
		assert.NotEmpty(t, files)
	})
}

// A registry that throttles still holds its host, on any kind of request and
// for either signal, and the held host is not asked again.
func TestARegistryThatThrottlesHoldsTheHost(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		match  func(string) bool
		status int
		code   string
	}{
		"429 on the manifest":                  {func(p string) bool { return strings.Contains(p, "/manifests/") }, http.StatusTooManyRequests, ""},
		"429 TOOMANYREQUESTS on the blob":      {func(p string) bool { return strings.Contains(p, "/blobs/") }, http.StatusTooManyRequests, "TOOMANYREQUESTS"},
		"503 TOOMANYREQUESTS on every request": {func(p string) bool { return p != "/v2/" }, http.StatusServiceUnavailable, "TOOMANYREQUESTS"},
	} {
		t.Run(name, func(t *testing.T) {
			reg := newFakeOCIRegistry(t, "charts/widget")
			reg.publish(t, "1.0.0", chartArchive(t, "widget", "1.0.0"), chartMeta("widget", "1.0.0"))
			seen := throttleRequests(reg, tc.match, tc.status, tc.code)

			_, err := PullOCIChartWithPlainHTTP(ctx, reg.repoRef()+":1.0.0", reg.host(), "", "")
			var limited *RateLimitedError
			require.ErrorAs(t, err, &limited)
			assert.Equal(t, reg.host(), limited.Source)

			before := seen.Load()
			_, err = PullOCIChartWithPlainHTTP(ctx, reg.repoRef()+":1.0.0", reg.host(), "", "")
			require.ErrorAs(t, err, &limited)
			assert.Equal(t, before, seen.Load(), "a held host is not asked again")
		})
	}

	t.Run("503 TOOMANYREQUESTS on the tag list", func(t *testing.T) {
		reg := newFakeOCIRegistry(t, "charts/widget")
		throttleRequests(reg, func(p string) bool { return strings.HasSuffix(p, "/tags/list") }, http.StatusServiceUnavailable, "TOOMANYREQUESTS")
		_, err := ListOCITagsWithPlainHTTP(ctx, reg.repoRef(), reg.host(), "", "")
		assert.ErrorIs(t, err, ErrRateLimit)
	})
}
