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

package crate

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

func TestLineSourceRefusesAnAddress(t *testing.T) {
	for name, src := range map[string]string{
		"an oci reference":     `source: {oci: {ref: "ghcr.io/org/kit-defs", version: "2.3.0"}}`,
		"a git repository":     `source: {git: {url: "https://github.com/org/kit", version: "2.3.0"}}`,
		"oci beside a name":    `source: {name: "kit-defs", version: "2.3.0", oci: "ghcr.io/org/kit-defs"}`,
		"a registry as a URL":  `source: {name: "kit-defs", version: "2.3.0", registry: "oci://ghcr.io/org"}`,
		"a registry as a host": `source: {name: "kit-defs", version: "2.3.0", registry: "ghcr.io/org"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCrate(sourceCrateFS("apiVersion: \"v2\"\n"+src+"\n", nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "vela crate registry add")
			assert.Contains(t, err.Error(), "v2/_version.cue")
		})
	}
}

func TestCheckRegistryRef(t *testing.T) {
	for _, ok := range []string{"", "catalog", "team-crates", "crates.internal"} {
		assert.NoError(t, naming.CheckRegistryRef(ok, "here"), ok)
	}
	for _, bad := range []string{"oci://ghcr.io/org", "ghcr.io/org/crates", "localhost:5000", "https://github.com/org/kit.git"} {
		err := naming.CheckRegistryRef(bad, "here")
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "vela crate registry add")
		assert.Contains(t, err.Error(), "here")
	}
}
