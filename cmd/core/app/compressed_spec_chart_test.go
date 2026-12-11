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

package app

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The decompressed spec ceiling is a chart value, passed to the controller as
// --max-decompressed-spec-bytes; a whole number or a quantity is passed as is.
func TestChartPassesTheDecompressedSpecCeiling(t *testing.T) {
	out, err := renderControllerWithout(t, nil)
	require.NoError(t, err)
	require.Contains(t, out[controllerTemplate], `"--max-decompressed-spec-bytes=64Mi"`)
	for value, flag := range map[interface{}]string{
		"128Mi":          `"--max-decompressed-spec-bytes=128Mi"`,
		float64(1 << 27): `"--max-decompressed-spec-bytes=134217728"`,
		"134217728":      `"--max-decompressed-spec-bytes=134217728"`,
		// The quantity grammar the flag parses, not only a suffix list.
		"1.5Gi": `"--max-decompressed-spec-bytes=1.5Gi"`,
		"1Pi":   `"--max-decompressed-spec-bytes=1Pi"`,
		"1e9":   `"--max-decompressed-spec-bytes=1e9"`,
		"1e+9":  `"--max-decompressed-spec-bytes=1e+9"`,
		"8Mi":   `"--max-decompressed-spec-bytes=8Mi"`,
	} {
		out, err := renderControllerWithout(t, map[string]interface{}{"compressedSpec": map[string]interface{}{"maxDecompressedBytes": value}})
		require.NoError(t, err, "%v", value)
		require.Contains(t, out[controllerTemplate], flag, "%v", value)
	}
}

// The chart refuses a ceiling the controller would refuse at start, so a bad value fails the
// install or upgrade instead of leaving vela-core crash-looping.
func TestChartRefusesADecompressedSpecCeilingThatIsNotPositive(t *testing.T) {
	for _, value := range []interface{}{float64(0), float64(-1), 1.5, "0", "-64Mi", "64MB", "", "1.5", "64m"} {
		_, err := renderControllerWithout(t, map[string]interface{}{"compressedSpec": map[string]interface{}{"maxDecompressedBytes": value}})
		require.ErrorContains(t, err, "compressedSpec.maxDecompressedBytes must be a positive whole number", "%v", value)
	}
	// Past the int64 the flag holds.
	for _, value := range []interface{}{"8Ei", "1e19", "99999999999999999999999", float64(1e20)} {
		_, err := renderControllerWithout(t, map[string]interface{}{"compressedSpec": map[string]interface{}{"maxDecompressedBytes": value}})
		require.ErrorContains(t, err, "compressedSpec.maxDecompressedBytes must be at most 9223372036854775807 bytes", "%v", value)
	}
	// Below the zstd decoder's 8 MiB window, which the flag refuses too.
	for _, value := range []interface{}{"1Mi", "8388607", float64(1 << 20), "4M"} {
		_, err := renderControllerWithout(t, map[string]interface{}{"compressedSpec": map[string]interface{}{"maxDecompressedBytes": value}})
		require.ErrorContains(t, err, "compressedSpec.maxDecompressedBytes must be at least 8Mi", "%v", value)
	}
}

// A release whose values predate compressedSpec upgrades with --reuse-values and gets the default.
func TestChartDecompressedSpecCeilingDefaultsWhenValuesPredateIt(t *testing.T) {
	out, err := renderControllerWithout(t, nil, "compressedSpec")
	require.NoError(t, err)
	require.Contains(t, out[controllerTemplate], `"--max-decompressed-spec-bytes=64Mi"`)
}
