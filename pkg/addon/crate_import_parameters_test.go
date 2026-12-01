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

package addon

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/crate"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

// publishedAwsS3 is the crate aws-s3 as a registry serves it.
func publishedAwsS3(t *testing.T) *crate.Crate {
	t.Helper()
	c, err := crate.ParseCrate(fstest.MapFS{
		"_crate.cue":                 {Data: []byte("crate: \"aws-s3\"\nversion: \"1.0.0\"\nparameter: {\n\tprovider: *\"aws\" | \"gcp\"\n\tversioned: *false | bool\n\ttags?: [string]: string\n}\n")},
		"v1/_version.cue":            {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/definitions/bucket.yaml": {Data: []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n")},
	})
	require.NoError(t, err)
	return c
}

// importingStorage is the addon storage importing aws-s3 from the registry
// catalog and passing it the parameters doc computes.
func importingStorage(t *testing.T, doc string) *InstallPackage {
	t.Helper()
	pkg := resourcesPackage("storage")
	pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true, Registry: "catalog", Version: "^1.0.0"}}
	pkg.Parameters = storageParams
	c, err := ParseConditions("storage", doc, storageParams)
	require.NoError(t, err)
	pkg.Conditions = c
	return pkg
}

// fetchRecorder serves c, or fails with err, and records what it was asked for.
type fetchRecorder struct {
	c     *crate.Crate
	err   error
	asked []string
}

func (f *fetchRecorder) fetch(_ context.Context, registry, name, version string) (*crate.Crate, error) {
	f.asked = append(f.asked, registry+"/"+name+"@"+version)
	return f.c, f.err
}

func TestImportedCrateParametersAreCheckedWhenPlanned(t *testing.T) {
	cases := map[string]struct {
		doc     string
		args    map[string]any
		fetch   *fetchRecorder
		asked   []string
		wantErr string
	}{
		"accepted": {doc: storageCrateParametersImported, args: map[string]any{"cloud": "gcp"},
			asked: []string{"catalog/aws-s3@^1.0.0"}},
		"a pattern field": {doc: `crates: "aws-s3": parameters: tags: team: "core"`,
			asked: []string{"catalog/aws-s3@^1.0.0"}},
		"an undeclared parameter": {doc: `crates: "aws-s3": parameters: bucketPrefix: "shop"`,
			asked:   []string{"catalog/aws-s3@^1.0.0"},
			wantErr: "addon storage: crate aws-s3 parameters: bucketPrefix: the crate declares no such parameter; it declares provider, tags, versioned"},
		"a value the schema refuses": {doc: `crates: "aws-s3": parameters: versioned: parameter.cloud`,
			asked:   []string{"catalog/aws-s3@^1.0.0"},
			wantErr: "addon storage: crate aws-s3 parameters: versioned: "},
		"no parameters, no fetch": {doc: `crates: "aws-s3": lines: [{apiVersion: "v1"}]`},
		"a crate that cannot be fetched": {doc: storageCrateParametersImported, fetch: &fetchRecorder{err: errors.New("registry \"catalog\" is unreachable")},
			asked:   []string{"catalog/aws-s3@^1.0.0"},
			wantErr: "addon storage: fetch crate aws-s3 to check its parameters: registry \"catalog\" is unreachable"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			pkg := importingStorage(t, tc.doc)
			planned, err := PlanFor(context.Background(), pkg, tc.args)
			require.NoError(t, err, "the plan itself fetches nothing")
			f := tc.fetch
			if f == nil {
				f = &fetchRecorder{c: publishedAwsS3(t)}
			}
			unchecked, err := CheckImportedCrateParameters(context.Background(), planned, f.fetch)
			assert.Equal(t, tc.asked, f.asked)
			assert.Empty(t, unchecked)
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

const storageCrateParametersImported = `crates: "aws-s3": parameters: {
	provider:  parameter.cloud
	versioned: parameter.versioning
}`

// A disabled import installs nothing, so its parameters are not checked.
func TestADisabledImportIsNotFetched(t *testing.T) {
	pkg := importingStorage(t, `crates: "aws-s3": parameters: bucketPrefix: "shop"`)
	pkg.Imports[0].Enabled = false
	planned, err := PlanFor(context.Background(), pkg, nil)
	require.NoError(t, err)
	f := &fetchRecorder{c: publishedAwsS3(t)}
	unchecked, err := CheckImportedCrateParameters(context.Background(), planned, f.fetch)
	require.NoError(t, err)
	assert.Empty(t, unchecked)
	assert.Empty(t, f.asked)
}

// A module import has no parameter schema, so any parameter is refused
// without a fetch.
func TestAModuleImportTakesNoParameters(t *testing.T) {
	pkg := importingStorage(t, `crates: "aws-s3": parameters: provider: "gcp"`)
	pkg.Imports[0] = CrateImport{Crate: "aws-s3", Enabled: true, Lines: map[string]crate.Source{"v1": {Name: "aws-s3-defs", Version: "1.0.0"}}}
	planned, err := PlanFor(context.Background(), pkg, nil)
	require.NoError(t, err)
	f := &fetchRecorder{}
	_, err = CheckImportedCrateParameters(context.Background(), planned, f.fetch)
	assert.Empty(t, f.asked)
	assert.EqualError(t, err, "addon storage: crate aws-s3 parameters: the crate declares none")

	_, err = CheckImportedCrateParameters(context.Background(), planned, nil)
	assert.EqualError(t, err, "addon storage: crate aws-s3 parameters: the crate declares none", "offline too")
}

// Without a fetcher, a published crate's parameters are left unchecked and
// named.
func TestImportedCrateParametersOffline(t *testing.T) {
	planned, err := PlanFor(context.Background(), importingStorage(t, `crates: "aws-s3": parameters: bucketPrefix: "shop"`), nil)
	require.NoError(t, err)
	unchecked, err := CheckImportedCrateParameters(context.Background(), planned, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"aws-s3"}, unchecked)
}

// vela addon enable, and its dry run, refuse a bad value for an imported
// crate before anything is applied.
func TestEnableChecksImportedCrateParameters(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		pkg := importingStorage(t, `crates: "aws-s3": parameters: bucketPrefix: "shop"`)
		cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithRESTMapper(mapperServing()).Build()
		var events []string
		h := NewAddonInstaller(context.Background(), cli, nil, recordingApplicator{&events}, nil, &Registry{Name: "r"}, nil, nil, nil)
		h.skipVersionValidate = true
		h.dryRun = dryRun
		f := &fetchRecorder{c: publishedAwsS3(t)}
		h.crateFetcher = f.fetch
		_, err := h.enableAddon(context.Background(), pkg)
		require.Error(t, err)
		assert.Equal(t, "addon storage: crate aws-s3 parameters: bucketPrefix: the crate declares no such parameter; it declares provider, tags, versioned", err.Error())
		assert.Empty(t, events, "nothing is applied")
		assert.Equal(t, []string{"catalog/aws-s3@^1.0.0"}, f.asked)
	}
}
