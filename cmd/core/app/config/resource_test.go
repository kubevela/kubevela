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

package config

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func TestResourceConfigDecompressedSpecCeilingDefault(t *testing.T) {
	require.Equal(t, v1beta1.DefaultMaxDecompressedSpecBytes, NewResourceConfig().MaxDecompressedSpecBytes.Value())
}

func TestResourceConfigPassesTheDecompressedSpecCeilingToTheDecoder(t *testing.T) {
	t.Cleanup(func() {
		require.NoError(t, v1beta1.SetMaxDecompressedSpecBytes(v1beta1.DefaultMaxDecompressedSpecBytes))
	})
	c := NewResourceConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	c.AddFlags(fs)
	require.NoError(t, fs.Parse([]string{"--max-decompressed-spec-bytes=128Mi"}))
	c.SyncToResourceGlobals()
	require.Equal(t, int64(128<<20), v1beta1.MaxDecompressedSpecBytes())
	require.Equal(t, "64Mi", fs.Lookup("max-decompressed-spec-bytes").DefValue)
}

func TestResourceConfigRefusesADecompressedSpecCeilingThatIsNotPositive(t *testing.T) {
	for _, v := range []string{"0", "-1", "-64Mi"} {
		c := NewResourceConfig()
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		c.AddFlags(fs)
		require.ErrorContains(t, fs.Parse([]string{"--max-decompressed-spec-bytes=" + v}), "must be positive", v)
	}
}

func TestResourceConfigRefusesADecompressedSpecCeilingBelowTheZstdWindow(t *testing.T) {
	for _, v := range []string{"1Mi", "8388607", "4M"} {
		c := NewResourceConfig()
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		c.AddFlags(fs)
		require.Error(t, fs.Parse([]string{"--max-decompressed-spec-bytes=" + v}), v)
	}
	c := NewResourceConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	c.AddFlags(fs)
	require.NoError(t, fs.Parse([]string{"--max-decompressed-spec-bytes=8Mi"}))
	require.Equal(t, int64(8<<20), c.MaxDecompressedSpecBytes.Value())
}
