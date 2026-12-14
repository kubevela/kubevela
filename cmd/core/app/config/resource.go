/*
Copyright 2025 The KubeVela Authors.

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
	"fmt"

	"github.com/spf13/pflag"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

// ResourceConfig contains resource management configuration.
type ResourceConfig struct {
	MaxDispatchConcurrent int
	// MaxDecompressedSpecBytes is the most the compressed spec of one ResourceTracker or
	// ApplicationRevision may decode to (v1beta1.MaxDecompressedSpecBytes).
	MaxDecompressedSpecBytes ByteQuantity
}

// NewResourceConfig creates a new ResourceConfig with defaults.
func NewResourceConfig() *ResourceConfig {
	return &ResourceConfig{
		MaxDispatchConcurrent:    10,
		MaxDecompressedSpecBytes: ByteQuantity(v1beta1.DefaultMaxDecompressedSpecBytes),
	}
}

// AddFlags registers resource configuration flags.
func (c *ResourceConfig) AddFlags(fs *pflag.FlagSet) {
	fs.IntVar(&c.MaxDispatchConcurrent,
		"max-dispatch-concurrent",
		c.MaxDispatchConcurrent,
		"Set the max dispatch concurrent number, default is 10")
	fs.Var((*specCeiling)(&c.MaxDecompressedSpecBytes),
		"max-decompressed-spec-bytes",
		"The most bytes the compressed spec of one ResourceTracker or ApplicationRevision may decode to, a quantity of at "+
			"least 8Mi (e.g. 128Mi). A larger one is not decoded: its Application stops with an error naming this flag, and a "+
			"tracker that would grow past it is not written, so its resources are not dispatched. Each decode may hold this "+
			"much memory, so raise it only as far as such an object needs. It cannot be set lower than 8Mi: the zstd decoder "+
			"works in an 8MiB window whatever the ceiling, so a lower one would not lower what a decode may hold.")
}

// specCeiling is --max-decompressed-spec-bytes: a ByteQuantity of at least
// v1beta1.MinMaxDecompressedSpecBytes.
type specCeiling ByteQuantity

func (q *specCeiling) String() string { return (*ByteQuantity)(q).String() }

func (q *specCeiling) Type() string { return (*ByteQuantity)(q).Type() }

func (q *specCeiling) Set(s string) error {
	var v ByteQuantity
	if err := v.Set(s); err != nil {
		return err
	}
	if v.Value() < v1beta1.MinMaxDecompressedSpecBytes {
		return fmt.Errorf("must be at least 8Mi (%d bytes), the zstd decoder's window, got %s", v1beta1.MinMaxDecompressedSpecBytes, s)
	}
	*q = specCeiling(v)
	return nil
}

// SyncToResourceGlobals syncs the parsed configuration values to resource package global variables.
// This should be called after flag parsing to ensure the resource keeper uses the configured values.
//
// NOTE: This method exists for backward compatibility with legacy code that depends on global
// variables in the resourcekeeper package. The long-term goal should be to refactor to use
// dependency injection rather than globals.
//
// The flow is: CLI flags -> ResourceConfig struct fields -> resourcekeeper globals (via this method)
func (c *ResourceConfig) SyncToResourceGlobals() {
	resourcekeeper.MaxDispatchConcurrent = c.MaxDispatchConcurrent
	// The flag refuses a value that is not positive, which is all the setter refuses (the flag
	// also refuses one below MinMaxDecompressedSpecBytes, which the setter allows for tests).
	if err := v1beta1.SetMaxDecompressedSpecBytes(c.MaxDecompressedSpecBytes.Value()); err != nil {
		klog.ErrorS(err, "Ignoring --max-decompressed-spec-bytes")
	}
}
