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
	"fmt"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// decompressedSpecCeiling is the --max-decompressed-spec-bytes flag: the most the compressed spec
// of one ResourceTracker or ApplicationRevision may decode to (v1beta1.MaxDecompressedSpecBytes).
// Like the other resourcekeeper flags it sets the global as it is parsed.
type decompressedSpecCeiling struct{}

// String implements pflag.Value.
func (decompressedSpecCeiling) String() string {
	return resource.NewQuantity(v1beta1.MaxDecompressedSpecBytes(), resource.BinarySI).String()
}

// Set implements pflag.Value. It refuses a ceiling below v1beta1.MinMaxDecompressedSpecBytes:
// the zstd decoder works in an 8 MiB window whatever the ceiling, so a lower one would not lower
// what a decode may hold.
func (decompressedSpecCeiling) Set(s string) error {
	var q ByteQuantity
	if err := q.Set(s); err != nil {
		return err
	}
	if q.Value() < v1beta1.MinMaxDecompressedSpecBytes {
		return fmt.Errorf("must be at least 8Mi (%d bytes), the zstd decoder's window, got %s", v1beta1.MinMaxDecompressedSpecBytes, s)
	}
	return v1beta1.SetMaxDecompressedSpecBytes(q.Value())
}

// Type implements pflag.Value.
func (decompressedSpecCeiling) Type() string { return "quantity" }
