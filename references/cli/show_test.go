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

package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
	"github.com/oam-dev/kubevela/references/docgen"
)

const BaseDir = "testdata"

var TestDir = filepath.Join(BaseDir, "show")

func TestCreateTestDir(t *testing.T) {
	if _, err := os.Stat(TestDir); err != nil && os.IsNotExist(err) {
		err := os.MkdirAll(TestDir, 0750)
		assert.NoError(t, err)
	}
}

func TestGenerateSideBar(t *testing.T) {
	workloadName := "component1"
	traitName := "trait1"

	cases := map[string]struct {
		reason       string
		capabilities []types.Capability
		versions     []*docgen.VersionDocs
		wantEntries  []string
		want         error
	}{
		"ComponentTypeAndTraitCapability": {
			reason: "valid capabilities",
			capabilities: []types.Capability{
				{
					Name: workloadName,
					Type: types.TypeComponentDefinition,
				},
				{
					Name: traitName,
					Type: types.TypeTrait,
				},
			},
			want: nil,
		},
		"VersionPagesOfOneDefinition": {
			reason: "version pages are listed under their definition only",
			capabilities: []types.Capability{
				{Name: workloadName, Type: types.TypeComponentDefinition},
				{Name: traitName, Type: types.TypeTrait},
			},
			versions: []*docgen.VersionDocs{{Name: traitName, Type: types.TypeTrait, Versions: []string{"3.1.2", "3.1.0"}}},
			wantEntries: []string{
				"  - [trait1](trait/trait1.md)\n    - [3.1.2](trait/trait1-v3.1.2.md)\n    - [3.1.0](trait/trait1-v3.1.0.md)\n",
				"  - [component1](componentDefinition/component1.md)\n- Traits\n",
			},
		},
		"VersionPagesOfEveryDefinition": {
			reason: "every definition with spec.version lists its versions, newest first; one without stays flat",
			capabilities: []types.Capability{
				{Name: workloadName, Type: types.TypeComponentDefinition},
				{Name: traitName, Type: types.TypeTrait},
				{Name: "plain1", Type: types.TypeTrait},
			},
			versions: []*docgen.VersionDocs{
				{Name: workloadName, Type: types.TypeComponentDefinition, Versions: []string{"2.0.0", "1.0.0"}},
				{Name: traitName, Type: types.TypeTrait, Versions: []string{"3.1.2", "3.1.0"}},
				{Name: "plain1", Type: types.TypeTrait},
			},
			wantEntries: []string{
				"  - [component1](componentDefinition/component1.md)\n    - [2.0.0](componentDefinition/component1-v2.0.0.md)\n    - [1.0.0](componentDefinition/component1-v1.0.0.md)\n- Traits\n",
				"  - [trait1](trait/trait1.md)\n    - [3.1.2](trait/trait1-v3.1.2.md)\n    - [3.1.0](trait/trait1-v3.1.0.md)\n",
				"  - [plain1](trait/plain1.md)\n",
			},
		},
		"CrossTypeRevisionPage": {
			reason: "the page --revision resolved to in another type is listed under that type's entry",
			capabilities: []types.Capability{
				{Name: traitName, Type: types.TypeTrait},
				{Name: traitName, Type: types.TypePolicy},
			},
			versions: []*docgen.VersionDocs{{Name: traitName, Type: types.TypeTrait, Versions: []string{"3.1.0"},
				Page: "trait1-v2.0.0", PageType: types.TypePolicy}},
			wantEntries: []string{
				"  - [trait1](trait/trait1.md)\n    - [3.1.0](trait/trait1-v3.1.0.md)\n- Workflow Steps\n",
				"  - [trait1](policy/trait1.md)\n    - [2.0.0](policy/trait1-v2.0.0.md)\n",
			},
		},
		"RevisionNumberPage": {
			reason: "a revision-number page without spec.version is listed once, after the version pages",
			capabilities: []types.Capability{
				{Name: traitName, Type: types.TypeTrait},
			},
			versions: []*docgen.VersionDocs{{Name: traitName, Type: types.TypeTrait, Versions: []string{"3.1.0"},
				Page: "trait1-v2", PageType: types.TypeTrait}},
			wantEntries: []string{
				"  - [trait1](trait/trait1.md)\n    - [3.1.0](trait/trait1-v3.1.0.md)\n    - [2](trait/trait1-v2.md)\n- Workflow Steps\n",
			},
		},
		"VersionPageNotDuplicated": {
			reason: "a resolved page that is already a version page is not listed twice",
			capabilities: []types.Capability{
				{Name: traitName, Type: types.TypeTrait},
			},
			versions: []*docgen.VersionDocs{{Name: traitName, Type: types.TypeTrait, Versions: []string{"3.1.2", "3.1.0"},
				Page: "trait1-v3.1.0", PageType: types.TypeTrait}},
			wantEntries: []string{
				"  - [trait1](trait/trait1.md)\n    - [3.1.2](trait/trait1-v3.1.2.md)\n    - [3.1.0](trait/trait1-v3.1.0.md)\n- Workflow Steps\n",
			},
		},
		"CrossTypeRevisionPageAlsoAVersion": {
			reason: "a resolved page of another type that is also a version of that type is listed once, in version order",
			capabilities: []types.Capability{
				{Name: traitName, Type: types.TypeTrait},
				{Name: traitName, Type: types.TypePolicy},
				{Name: "trait2", Type: types.TypePolicy},
			},
			versions: []*docgen.VersionDocs{
				{Name: traitName, Type: types.TypeTrait, Versions: []string{"3.1.0"},
					Page: "trait1-v2.0.0", PageType: types.TypePolicy},
				{Name: traitName, Type: types.TypePolicy, Versions: []string{"3.0.0", "2.0.0"}},
			},
			wantEntries: []string{
				"  - [trait1](trait/trait1.md)\n    - [3.1.0](trait/trait1-v3.1.0.md)\n- Workflow Steps\n",
				"  - [trait1](policy/trait1.md)\n    - [3.0.0](policy/trait1-v3.0.0.md)\n    - [2.0.0](policy/trait1-v2.0.0.md)\n  - [trait2](policy/trait2.md)\n",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Own temp dir so the test does not depend on TestCreateTestDir running first.
			dir := t.TempDir()
			got := generateSideBar(tc.capabilities, dir, tc.versions)
			if diff := cmp.Diff(tc.want, got, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ngenerateSideBar(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, SideBar)))
			assert.NoError(t, err)
			for _, c := range tc.capabilities {
				assert.Contains(t, string(data), c.Name)
			}
			for _, e := range tc.wantEntries {
				assert.Contains(t, string(data), e)
			}
		})
	}
}

func TestGenerateNavBar(t *testing.T) {
	assert.NoError(t, generateNavBar(TestDir))
	_, err := os.Stat(filepath.Clean(filepath.Join(TestDir, NavBar)))
	assert.NoError(t, err)
}

func TestGenerateIndexHTML(t *testing.T) {
	assert.NoError(t, generateIndexHTML(TestDir))
	_, err := os.Stat(filepath.Clean(filepath.Join(TestDir, IndexHTML)))
	assert.NoError(t, err)
}

func TestGenerateCustomCSS(t *testing.T) {
	assert.NoError(t, generateCustomCSS(TestDir))
	_, err := os.Stat(filepath.Clean(filepath.Join(TestDir, CSS)))
	assert.NoError(t, err)
}

func TestGenerateREADME(t *testing.T) {
	workloadName := "component1"
	traitName := "trait1"

	cases := map[string]struct {
		reason       string
		capabilities []types.Capability
		want         error
	}{
		"ComponentTypeAndTraitCapability": {
			reason: "valid capabilities",
			capabilities: []types.Capability{
				{
					Name: workloadName,
					Type: types.TypeComponentDefinition,
				},
				{
					Name: traitName,
					Type: types.TypeTrait,
				},
			},
			want: nil,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Own temp dir so the test does not depend on TestCreateTestDir running first.
			dir := t.TempDir()
			got := generateREADME(tc.capabilities, dir)
			if diff := cmp.Diff(tc.want, got, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ngenerateREADME(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, README)))
			assert.NoError(t, err)
			for _, c := range tc.capabilities {
				switch c.Type {
				case types.TypeComponentDefinition:
					assert.Contains(t, string(data), fmt.Sprintf("  - [%s](%s/%s.md)\n", c.Name, types.TypeComponentDefinition, c.Name))
				case types.TypeTrait:
					assert.Contains(t, string(data), fmt.Sprintf("  - [%s](%s/%s.md)\n", c.Name, types.TypeTrait, c.Name))
				}
			}
		})
	}
}

func TestGetWorkloadAndTraits(t *testing.T) {
	type want struct {
		workloads []string
		traits    []string
		policies  []string
	}

	var (
		workloadName = "component1"
		traitName    = "trait1"
		policyName   = "policy1"
	)

	cases := map[string]struct {
		reason       string
		capabilities []types.Capability
		want         want
	}{
		"ComponentTypeAndTraitCapability": {
			reason: "valid capabilities",
			capabilities: []types.Capability{
				{
					Name: workloadName,
					Type: types.TypeComponentDefinition,
				},
				{
					Name: traitName,
					Type: types.TypeTrait,
				},
			},
			want: want{
				workloads: []string{workloadName},
				traits:    []string{traitName},
			},
		},
		"PolicyTypeCapability": {
			capabilities: []types.Capability{
				{
					Name: policyName,
					Type: types.TypePolicy,
				},
			},
			want: want{
				policies: []string{policyName},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gotWorkloads, gotTraits, _, gotPolicies := getDefinitions(tc.capabilities)
			assert.Equal(t, tc.want, want{workloads: gotWorkloads, traits: gotTraits, policies: gotPolicies})
		})
	}
}

func TestDeleteTestDir(t *testing.T) {
	if _, err := os.Stat(BaseDir); err == nil {
		err := os.RemoveAll(BaseDir)
		assert.NoError(t, err)
	}
}

func TestParseShowRevision(t *testing.T) {
	cases := map[string]struct {
		in      string
		rev     int64
		version string
		wantErr bool
	}{
		"empty":              {in: ""},
		"revision number":    {in: "2", rev: 2},
		"v revision number":  {in: "v2", rev: 2},
		"semver":             {in: "1.2.3", version: "1.2.3"},
		"v semver":           {in: "v1.2.3", version: "1.2.3"},
		"semver prerelease":  {in: "1.2.3-beta.1", version: "1.2.3-beta.1"},
		"not a version":      {in: "abc", wantErr: true},
		"bare v":             {in: "v", wantErr: true},
		"wildcard not exact": {in: "1.x", wantErr: true},
		"double v semver":    {in: "vv1.2.3", wantErr: true},
		"double v revision":  {in: "vv2", wantErr: true},
		"partial major":      {in: "v3", rev: 3},
		"partial minor":      {in: "3.1", version: "3.1"},
		"v partial minor":    {in: "v3.1", version: "3.1"},
		"partial prerelease": {in: "3.1-beta", wantErr: true},
		"partial build":      {in: "3.1-beta.1", wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rev, version, err := parseShowRevision(tc.in)
			if tc.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "revision number (2, v2)")
				assert.Contains(t, err.Error(), "semantic version (1.2.3, v1.2.3)")
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tc.rev, rev)
			assert.Equal(t, tc.version, version)
		})
	}
}

func TestShowRevisionNeedsDefinitionName(t *testing.T) {
	for name, args := range map[string][]string{
		"web":       {"--web", "--revision", "3.1.2"},
		"docs only": {"--revision", "3"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			cmd := NewCapabilityShowCommand(common.Args{}, "", cmdutil.IOStreams{In: os.Stdin, Out: &out, ErrOut: &out})
			cmd.SetArgs(args)
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			err := cmd.Execute()
			assert.EqualError(t, err, "--revision needs a definition name, e.g. vela show webservice --web --revision 1.2.3")
		})
	}
}

func TestShowWithDefinitionNameParsesRevision(t *testing.T) {
	var out bytes.Buffer
	cmd := NewCapabilityShowCommand(common.Args{}, "", cmdutil.IOStreams{In: os.Stdin, Out: &out, ErrOut: &out})
	cmd.SetArgs([]string{"webservice", "-n", "default", "--revision", "abc"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	err := cmd.Execute()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), `invalid revision "abc"`)
	assert.NotContains(t, err.Error(), "needs a definition name")
}

func TestAppendVersionsSection(t *testing.T) {
	dir := t.TempDir()
	mainPage := filepath.Join(dir, string(types.TypeComponentDefinition), "semver-demo.md")
	assert.NoError(t, os.MkdirAll(filepath.Dir(mainPage), 0750))
	assert.NoError(t, os.WriteFile(mainPage, []byte("# semver-demo\n"), 0600))

	docs := &docgen.VersionDocs{Name: "semver-demo", Type: types.TypeComponentDefinition,
		Versions: []string{"3.1.3", "3.1.2", "1.0.0"}}
	assert.NoError(t, appendVersionsSection(dir, docs))

	data, err := os.ReadFile(filepath.Clean(mainPage))
	assert.NoError(t, err)
	assert.Equal(t, "# semver-demo\n\n## Versions\n\n"+
		"- [3.1.3](componentDefinition/semver-demo-v3.1.3.md)\n"+
		"- [3.1.2](componentDefinition/semver-demo-v3.1.2.md)\n"+
		"- [1.0.0](componentDefinition/semver-demo-v1.0.0.md)\n", string(data))

	// A definition without spec.version keeps its page as it is, even when the page does not exist.
	plain := &docgen.VersionDocs{Name: "plain-demo", Type: types.TypeComponentDefinition}
	assert.NoError(t, appendVersionsSection(dir, plain))
	assert.NoFileExists(t, filepath.Join(dir, string(types.TypeComponentDefinition), "plain-demo.md"))
}
