/*
Copyright 2021 The KubeVela Authors.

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

package appfile

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/oam"
)

// --- parseTypeRef ---

func TestParseTypeRef_Form1(t *testing.T) {
	form, crateName, av, name, err := parseTypeRef("bucket")
	require.NoError(t, err)
	assert.Equal(t, 1, form)
	assert.Equal(t, "", crateName)
	assert.Equal(t, "", av)
	assert.Equal(t, "bucket", name)
}

func TestParseTypeRef_Form3(t *testing.T) {
	form, crateName, av, name, err := parseTypeRef("s3/v1/bucket")
	require.NoError(t, err)
	assert.Equal(t, 3, form)
	assert.Equal(t, "s3", crateName)
	assert.Equal(t, "v1", av)
	assert.Equal(t, "bucket", name)
}

// allowCrateRevisionPins lets a crate type pin a revision for the rest of the test.
func allowCrateRevisionPins(t *testing.T) {
	t.Helper()
	orig := oam.AllowCrateRevisionPins
	oam.AllowCrateRevisionPins = true
	t.Cleanup(func() { oam.AllowCrateRevisionPins = orig })
}

func TestParseTypeRef_CrateRevisionPins(t *testing.T) {
	orig := oam.AllowCrateRevisionPins
	t.Cleanup(func() { oam.AllowCrateRevisionPins = orig })

	require.False(t, oam.AllowCrateRevisionPins, "a crate type takes no revision pin by default")
	_, _, _, _, err := parseTypeRef("s3/v1/bucket@v3")
	require.Error(t, err)
	assert.True(t, IsTypeReferenceError(err))
	assert.EqualError(t, err, `type "s3/v1/bucket@v3" pins a revision of a crate type: s3/v1/bucket names API line v1, `+
		`and the crate's version is set by the Application that installs it; write s3/v1/bucket`)
	for _, typ := range []string{"s3/v1/bucket", "webservice@v3", "webservice"} {
		_, _, _, _, err = parseTypeRef(typ)
		assert.NoError(t, err, typ)
	}

	oam.AllowCrateRevisionPins = true
	for typ, want := range map[string]string{
		"s3/v1/@v3":          `type "s3/v1/@v3": the crate and name must not be empty; write <crate>/<line>/<name>`,
		"s3/v1/bucket@":      `type "s3/v1/bucket@": "" is not a revision pin; write s3/v1/bucket@v<n>`,
		"s3/v1/bucket@three": `type "s3/v1/bucket@three": "three" is not a revision pin; write s3/v1/bucket@v<n>`,
		"s3/v1/bucket@v":     `type "s3/v1/bucket@v": "v" is not a revision pin; write s3/v1/bucket@v<n>`,
	} {
		_, _, _, _, err := parseTypeRef(typ)
		assert.EqualError(t, err, want, typ)
	}
	form, _, av, name, err := parseTypeRef("s3/v1/bucket@v3")
	require.NoError(t, err, "allowed with --allow-crate-revision-pins")
	assert.Equal(t, 3, form)
	assert.Equal(t, "v1", av)
	assert.Equal(t, "bucket@v3", name)
}

func TestParseTypeRef_InvalidTwoSegment(t *testing.T) {
	_, _, _, _, err := parseTypeRef("s3/bucket")
	require.Error(t, err)
	assert.EqualError(t, err, `type "s3/bucket" has two segments; write a definition name, or <crate>/<line>/<name>`)
}

func TestParseTypeRef_TooManySegments(t *testing.T) {
	_, _, _, _, err := parseTypeRef("a/b/c/d")
	assert.EqualError(t, err, `type "a/b/c/d" has 4 segments; write a definition name, or <crate>/<line>/<name>`)
}

func TestParseTypeRef_NotALine(t *testing.T) {
	_, _, _, _, err := parseTypeRef("s3/latest/bucket")
	assert.EqualError(t, err, `type "s3/latest/bucket": "latest" is not a line; a line is v<N>, v<N>alpha<N> or v<N>beta<N>, as v1, v1alpha1, v2beta2`)
}

func TestParseTypeRef_Empty(t *testing.T) {
	form, _, _, name, err := parseTypeRef("")
	require.NoError(t, err)
	assert.Equal(t, 1, form)
	assert.Equal(t, "", name)
}

func TestParseTypeRef_SingleChar(t *testing.T) {
	form, _, _, name, err := parseTypeRef("x")
	require.NoError(t, err)
	assert.Equal(t, 1, form)
	assert.Equal(t, "x", name)
}

func TestParseTypeRef_HyphensInName(t *testing.T) {
	form, crateName, av, name, err := parseTypeRef("aws-s3/v2/my-bucket")
	require.NoError(t, err)
	assert.Equal(t, 3, form)
	assert.Equal(t, "aws-s3", crateName)
	assert.Equal(t, "v2", av)
	assert.Equal(t, "my-bucket", name)
}

// API version segment must follow the Kubernetes stability convention ^v\d+(alpha\d+|beta\d+)?$.
// Values like v1.2, v1.0, or "latest" must be rejected.
func TestParseTypeRef_InvalidAPIVersion_Dot(t *testing.T) {
	for _, tc := range []string{"s3/v1.2/bucket", "s3/v1.0/widget", "s3/latest/bucket"} {
		_, _, _, _, err := parseTypeRef(tc)
		require.Errorf(t, err, "expected error for %q", tc)
		assert.Contains(t, err.Error(), "is not a line", "input: %q", tc)
	}
}

// Segments must be slash-separated; a dash used instead of a slash (e.g. s3/v1-bucket
// when the intent was s3/v1/bucket) must be rejected as an invalid two-segment type.
func TestParseTypeRef_SlashSeparatedOnly(t *testing.T) {
	_, _, _, _, err := parseTypeRef("s3/v1-bucket")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "has two segments; write a definition name, or <crate>/<line>/<name>")
}

func TestParseTypeRef_HyphenOnlyName_IsForm1(t *testing.T) {
	form, _, _, name, err := parseTypeRef("my-component")
	require.NoError(t, err)
	assert.Equal(t, 1, form)
	assert.Equal(t, "my-component", name)
}
