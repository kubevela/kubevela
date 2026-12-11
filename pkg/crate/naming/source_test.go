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

package naming

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsVersionRange(t *testing.T) {
	for _, r := range []string{"~1.2.0", "^2.3.0", ">=1.2.0 <2.0.0", ">=1.2.0, <2.0.0", "1.2.x", "*", "1.x || 2.x"} {
		assert.True(t, IsVersionRange(r), r)
	}
	for _, v := range []string{"", "1.2.0", "1.2.0-rc.1", "1.0.0-alpha.xenial", "1.0.0+build.x86", "v1.2.0", "2.3", "latest", "~nope"} {
		assert.False(t, IsVersionRange(v), v)
	}
}

func TestCheckVersion(t *testing.T) {
	for _, ok := range []string{"", "1.2.0", "1.2.0-rc.1", "~1.2.0", ">=1.2.0 <2.0.0"} {
		assert.NoError(t, CheckVersion(ok, "here"), ok)
	}
	for _, bad := range []string{"v1.2.0", "2.3", "latest", "~nope"} {
		err := CheckVersion(bad, "here")
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "here")
		assert.Contains(t, err.Error(), "exact version or a range")
	}
}

func TestResolveRange(t *testing.T) {
	tags := []string{"1.1.0", "1.2.0", "1.2.3", "1.3.0", "2.0.0", "1.2.4-rc.1", "v1.2.9", "latest"}

	got, err := ResolveRange("~1.2.0", tags)
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", got, "highest match; a prerelease and a v-prefixed tag are not versions it matches")

	got, err = ResolveRange(">=1.2.0 <2.0.0", tags)
	require.NoError(t, err)
	assert.Equal(t, "1.3.0", got)

	_, err = ResolveRange("~3.0.0", tags)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"~3.0.0"`)
	assert.Contains(t, err.Error(), "1.1.0, 1.2.0, 1.2.3, 1.2.4-rc.1, 1.3.0, 2.0.0")

	_, err = ResolveRange("~1.0.0", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no versions are published")
}

// Every name a crate can be published under is a lowercase DNS label; the
// rest are refused, naming where they were written.
func TestCheckCrateName(t *testing.T) {
	for _, name := range []string{"s3", "widget", "aws-s3", "e2e-widget", "a", "kit-inline", strings.Repeat("a", 63)} {
		assert.NoError(t, CheckCrateName(name, "the component"), name)
	}
	for _, name := range []string{"", "Widget", "Widget-Kit", "Bad_Name", "a.b", "a/b", "..", "widget kit",
		"x too many requests", "-widget", "widget-", strings.Repeat("a", 64)} {
		err := CheckCrateName(name, "the component")
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "in the component")
		assert.Contains(t, err.Error(), "lowercase DNS label")
		assert.NotContains(t, err.Error(), "_crate.cue", "a module name is checked too")
	}
	long := strings.Repeat("x", 10000)
	err := CheckCrateName(long, "the component")
	require.Error(t, err)
	assert.Less(t, len(err.Error()), 1000, "the refused name is repeated capped")
}
