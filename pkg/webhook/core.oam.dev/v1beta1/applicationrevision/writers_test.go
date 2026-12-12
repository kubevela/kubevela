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

package applicationrevision

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

// --revision-writers refuses an entry that could never match a writer, so a slip in the list
// stops vela-core starting rather than silently admitting nobody.
func TestRevisionWritersAreCheckedWhenParsed(t *testing.T) {
	parse := func(args ...string) ([]string, error) {
		var writers []string
		fs := pflag.NewFlagSet("x", pflag.ContinueOnError)
		AddWritersFlag(fs, &writers)
		err := fs.Parse(args)
		return writers, err
	}
	got, err := parse("--revision-writers=system:serviceaccount:velero:velero,group:platform")
	require.NoError(t, err)
	require.Equal(t, []string{"system:serviceaccount:velero:velero", "group:platform"}, got)
	got, err = parse("--revision-writers=a", "--revision-writers=group:b")
	require.NoError(t, err)
	require.Equal(t, []string{"a", "group:b"}, got, "repeated, the flag adds")
	got, err = parse(`--revision-writers="oidc:a,b",group:c`)
	require.NoError(t, err)
	require.Equal(t, []string{"oidc:a,b", "group:c"}, got, "read as CSV, so a quoted entry keeps its comma")
	got, err = parse("--revision-writers=")
	require.NoError(t, err)
	require.Empty(t, got, "an empty value lists no one")
	got, err = parse()
	require.NoError(t, err)
	require.Empty(t, got)

	for _, bad := range []string{"a, group:b", "a,,b", "group:", " a", "group: b", `"a`} {
		_, err := parse("--revision-writers=" + bad)
		require.Error(t, err, bad)
	}
}
