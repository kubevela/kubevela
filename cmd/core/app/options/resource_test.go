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

package options

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func decompressedSpecFlags(t *testing.T) *pflag.FlagSet {
	t.Helper()
	t.Cleanup(func() {
		require.NoError(t, v1beta1.SetMaxDecompressedSpecBytes(v1beta1.DefaultMaxDecompressedSpecBytes))
	})
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	for _, f := range NewCoreOptions().Flags().FlagSets {
		fs.AddFlagSet(f)
	}
	return fs
}

func TestDecompressedSpecCeilingFlagDefaultsToTheBuiltInCeiling(t *testing.T) {
	fs := decompressedSpecFlags(t)
	require.Equal(t, "64Mi", fs.Lookup("max-decompressed-spec-bytes").DefValue)
	require.Equal(t, v1beta1.DefaultMaxDecompressedSpecBytes, v1beta1.MaxDecompressedSpecBytes())
}

func TestDecompressedSpecCeilingFlagSetsTheDecoder(t *testing.T) {
	fs := decompressedSpecFlags(t)
	require.NoError(t, fs.Parse([]string{"--max-decompressed-spec-bytes=128Mi"}))
	require.Equal(t, int64(128<<20), v1beta1.MaxDecompressedSpecBytes())
}

func TestDecompressedSpecCeilingFlagRefusesACeilingThatIsNotPositive(t *testing.T) {
	for _, v := range []string{"0", "-1", "-64Mi"} {
		fs := decompressedSpecFlags(t)
		require.ErrorContains(t, fs.Parse([]string{"--max-decompressed-spec-bytes=" + v}), "must be positive", v)
		require.Equal(t, v1beta1.DefaultMaxDecompressedSpecBytes, v1beta1.MaxDecompressedSpecBytes(), v)
	}
}

func TestDecompressedSpecCeilingFlagRefusesACeilingBelowTheZstdWindow(t *testing.T) {
	for _, v := range []string{"1Mi", "8388607", "4M"} {
		fs := decompressedSpecFlags(t)
		require.Error(t, fs.Parse([]string{"--max-decompressed-spec-bytes=" + v}), v)
		require.Equal(t, v1beta1.DefaultMaxDecompressedSpecBytes, v1beta1.MaxDecompressedSpecBytes(), v)
	}
	fs := decompressedSpecFlags(t)
	require.NoError(t, fs.Parse([]string{"--max-decompressed-spec-bytes=8Mi"}))
	require.Equal(t, int64(8<<20), v1beta1.MaxDecompressedSpecBytes())
}
