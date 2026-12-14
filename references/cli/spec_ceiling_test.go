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

package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// VELA_MAX_DECOMPRESSED_SPEC_BYTES raises the ceiling the CLI decodes trackers and revisions
// through, as vela-core's --max-decompressed-spec-bytes does for the controller, with the same
// parsing and minimum. Unset, the default stands; a value it refuses is reported and ignored.
func TestMaxDecompressedSpecBytesEnv(t *testing.T) {
	t.Cleanup(func() {
		require.NoError(t, v1beta1.SetMaxDecompressedSpecBytes(v1beta1.DefaultMaxDecompressedSpecBytes))
	})
	for name, tc := range map[string]struct {
		value   string
		want    int64
		warning string
	}{
		"unset":        {want: v1beta1.DefaultMaxDecompressedSpecBytes},
		"raised":       {value: "256Mi", want: 256 << 20},
		"plain bytes":  {value: "134217728", want: 128 << 20},
		"below 8Mi":    {value: "1Mi", want: v1beta1.DefaultMaxDecompressedSpecBytes, warning: "must be at least 8Mi"},
		"not a size":   {value: "lots", want: v1beta1.DefaultMaxDecompressedSpecBytes, warning: "lots"},
		"not positive": {value: "-1", want: v1beta1.DefaultMaxDecompressedSpecBytes, warning: "must be at least 8Mi"},
		"beyond zstd":  {value: "4Ei", want: v1beta1.DefaultMaxDecompressedSpecBytes, warning: "zstd"},
		// 2^64 + 128Mi, which an unchecked int64 conversion wraps to 128Mi.
		"beyond int64": {value: "18446744073843769344", want: v1beta1.DefaultMaxDecompressedSpecBytes, warning: "must be at most"},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, v1beta1.SetMaxDecompressedSpecBytes(v1beta1.DefaultMaxDecompressedSpecBytes))
			t.Setenv(MaxDecompressedSpecBytesEnvName, tc.value)
			var out bytes.Buffer
			applyMaxDecompressedSpecBytesEnv(&out)
			require.Equal(t, tc.want, v1beta1.MaxDecompressedSpecBytes())
			if tc.warning == "" {
				require.Empty(t, out.String())
				return
			}
			require.Contains(t, out.String(), MaxDecompressedSpecBytesEnvName)
			require.Contains(t, out.String(), tc.warning)
		})
	}
}
