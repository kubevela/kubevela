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
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCrate_TierKStatusIsOnByDefault(t *testing.T) {
	parsed, err := ParseCrateDir(minimalCrateDir(t))
	require.NoError(t, err)
	assert.Equal(t, TierKStatus{}, parsed.KStatus, "the crate tier is checked, not strict, nothing excluded")
	assert.Equal(t, TierKStatus{}, parsed.Lines["v1"].KStatus)
}

func TestParseCrate_ReadsTierKStatusBlocks(t *testing.T) {
	dir := minimalCrateDir(t)
	writeFile(t, filepath.Join(dir, "_crate.cue"), "crate: \"minimal\"\nversion: \"1.0.0\"\nkstatus: enabled: false\n")
	writeFile(t, filepath.Join(dir, "v1", "_version.cue"), "apiVersion: \"v1\"\nkstatus: strict: true\n")

	parsed, err := ParseCrateDir(dir)
	require.NoError(t, err)
	assert.True(t, parsed.KStatus.Disabled)
	assert.False(t, parsed.Lines["v1"].KStatus.Disabled, "a block that sets only strict leaves kstatus on")
	assert.True(t, parsed.Lines["v1"].KStatus.Strict)
}

func TestParseCrate_RefusesAMalformedTierKStatusBlock(t *testing.T) {
	cases := map[string]string{
		"an unknown key":       "apiVersion: \"v1\"\nkstatus: {enabled: true, strcit: true}\n",
		"exclude in the block": "apiVersion: \"v1\"\nkstatus: exclude: [{kind: \"Composition\"}]\n",
		"the true shorthand":   "apiVersion: \"v1\"\nkstatus: true\n",
	}
	for name, version := range cases {
		t.Run(name, func(t *testing.T) {
			dir := minimalCrateDir(t)
			writeFile(t, filepath.Join(dir, "v1", "_version.cue"), version)
			_, err := ParseCrateDir(dir)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "v1/_version.cue")
			assert.Contains(t, err.Error(), "kstatus")
		})
	}
}

func TestParseCrate_ReadsTheExcludeMarker(t *testing.T) {
	dir := minimalCrateDir(t)
	writeFile(t, filepath.Join(dir, "v1", "auxiliary", "composition.yaml"), `# Compositions report no readiness.
# +kstatus=exclude
apiVersion: apiextensions.crossplane.io/v1
kind: Composition
metadata:
  name: widgets.example.com
---
apiVersion: apiextensions.crossplane.io/v1
kind: Composition
metadata:
  name: checked.example.com # +kstatus=exclude only counts at the top
---

# +kstatus=exclude

apiVersion: apiextensions.crossplane.io/v1
kind: Composition
metadata:
  name: spaced.example.com
`)
	writeFile(t, filepath.Join(dir, "v1", "auxiliary", "policy.cue"), `// An IAM policy, ready once accepted.
// +kstatus=exclude
apiVersion: "iam.aws.upbound.io/v1beta1"
kind:       "Policy"
metadata: name: "reader"
`)
	writeFile(t, filepath.Join(dir, "auxiliary", "plain.cue"), `apiVersion: "v1"
kind:       "ConfigMap"
metadata: name: "settings" // +kstatus=exclude is not a leading comment
`)

	parsed, err := ParseCrateDir(dir)
	require.NoError(t, err)
	assert.Empty(t, parsed.KStatus.Exclude)
	assert.Equal(t, []ObjectRef{
		{Group: "apiextensions.crossplane.io", Kind: "Composition", Name: "widgets.example.com"},
		{Group: "apiextensions.crossplane.io", Kind: "Composition", Name: "spaced.example.com"},
		{Group: "iam.aws.upbound.io", Kind: "Policy", Name: "reader"},
	}, parsed.Lines["v1"].KStatus.Exclude)
	assert.Len(t, parsed.Lines["v1"].Auxiliary, 4, "the marker changes nothing about what installs")
}

func TestParseCrate_ReadsTheExcludeMarkerInHub(t *testing.T) {
	dir := minimalCrateDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "auxiliary", "hub"), 0o750))
	writeFile(t, filepath.Join(dir, "auxiliary", "hub", "ns.yaml"), "# +kstatus=exclude\napiVersion: v1\nkind: Namespace\nmetadata:\n  name: widgets\n")
	parsed, err := ParseCrateDir(dir)
	require.NoError(t, err)
	assert.Equal(t, []ObjectRef{{Kind: "Namespace", Name: "widgets"}}, parsed.KStatus.Exclude)
}
