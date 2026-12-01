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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// storageParams is the addon storage's parameter.cue.
const storageParams = "parameter: {\n\tcloud: *\"aws\" | \"gcp\"\n\tregion?: string\n\tversioning: *false | bool\n}\n"

// storageCrateFiles is the crate aws-s3 with parameters, its v2 line
// installing only with versioning.
func storageCrateFiles() map[string]string {
	files := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	files["crates/aws-s3/_crate.cue"] = "crate: \"aws-s3\"\nversion: \"0.1.0\"\nparameter: {\n\tprovider: *\"aws\" | \"gcp\"\n\tversioned: *false | bool\n\tregion?: string\n}\n"
	files["crates/aws-s3/v2/_version.cue"] = "apiVersion: \"v2\"\nenabled: parameter.versioned\n"
	return files
}

// storagePackage is the addon storage passing its inline crate aws-s3
// the parameters doc computes.
func storagePackage(t *testing.T, doc string) *InstallPackage {
	t.Helper()
	pkg := inlineCratePackage(t, storageCrateFiles())
	pkg.Parameters = storageParams
	c, err := ParseConditions("storage", doc, storageParams)
	require.NoError(t, err)
	pkg.Conditions = c
	return pkg
}

const storageCrateParameters = `crates: "aws-s3": parameters: {
	provider:  parameter.cloud
	region:    parameter.region
	versioned: parameter.versioning
}`

func TestCrateParametersAreReadAsWritten(t *testing.T) {
	c, err := ParseConditions("storage", storageCrateParameters, storageParams)
	require.NoError(t, err)
	assert.Equal(t, "{\n\tprovider:  parameter.cloud\n\tregion:    parameter.region\n\tversioned: parameter.versioning\n}", c.Crates["aws-s3"].Parameters)
}

func TestCrateParametersRefusals(t *testing.T) {
	cases := map[string]struct{ doc, wantErr string }{
		"an undeclared parameter": {`crates: "aws-s3": parameters: provider: parameter.clould`,
			"addon storage: metadata.cue: crates.aws-s3: parameters: reads parameter.clould, which the parameters do not declare"},
		"not a struct": {`crates: "aws-s3": parameters: parameter.cloud`,
			"addon storage: metadata.cue: crates.aws-s3: parameters: must be a struct"},
		"a comprehension": {`crates: "aws-s3": parameters: {if parameter.versioning {versioned: true}}`,
			"addon storage: metadata.cue: crates.aws-s3: parameters: write each value as a field, not as a comprehension or an embedded value"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConditions("storage", tc.doc, storageParams)
			require.Error(t, err)
			assert.Equal(t, tc.wantErr, err.Error())
		})
	}
}

// A field reading a parameter left unset is left out, so the crate's own
// default applies.
func TestPlanComputesCrateParameters(t *testing.T) {
	pkg := storagePackage(t, storageCrateParameters)
	plan, err := PlanAddon(context.Background(), pkg, map[string]any{"cloud": "gcp"})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"provider": "gcp", "versioned": false}, plan.Crates["aws-s3"].Parameters)
	assert.Equal(t, map[string]any{"provider": "gcp", "versioned": false}, plan.CrateParameters("aws-s3"))

	plan, err = PlanAddon(context.Background(), pkg, map[string]any{"region": "eu-west-1", "versioning": true})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"provider": "aws", "region": "eu-west-1", "versioned": true}, plan.Crates["aws-s3"].Parameters)
}

func TestPlanRefusesParametersTheInlineCrateRefuses(t *testing.T) {
	pkg := storagePackage(t, `crates: "aws-s3": parameters: versioned: parameter.cloud`)
	_, err := PlanAddon(context.Background(), pkg, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon storage: crate aws-s3 parameters: versioned: ")

	pkg = storagePackage(t, `crates: "aws-s3": parameters: bucketPrefix: "shop"`)
	_, err = PlanAddon(context.Background(), pkg, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon storage: crate aws-s3 parameters: bucketPrefix: ")
}

func TestCrateParametersNameACrateTheAddonHas(t *testing.T) {
	pkg := storagePackage(t, `crates: rds: parameters: engine: "postgres"`)
	_, err := PlanAddon(context.Background(), pkg, nil)
	require.Error(t, err)
	assert.Equal(t, "addon storage: metadata.cue: crates.rds names a crate the addon neither ships nor imports", err.Error())
}

// An inline crate decides its lines with the parameters the plan passes it.
func TestCLIPassesAnInlineCrateItsParameters(t *testing.T) {
	for _, versioned := range []bool{true, false} {
		pkg := inlineCratePackage(t, storageCrateFiles())
		pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0", Crates: map[string]CratePlan{"aws-s3": {Parameters: map[string]any{"versioned": versioned}}}}
		app, err := cliInstall(t, pkg)
		require.NoError(t, err)
		owned := ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
		if versioned {
			assert.Contains(t, owned, "aws-s3-v2-defs")
		} else {
			assert.NotContains(t, owned, "aws-s3-v2-defs")
		}
	}
}

// An imported crate is fetched where it renders, and validates its
// parameters there.
func TestCLIPassesAnImportedCrateItsParameters(t *testing.T) {
	pkg := resourcesPackage("storage")
	pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true, Version: "1.0.0"}}
	pkg.Plan = &Plan{Crates: map[string]CratePlan{"aws-s3": {Parameters: map[string]any{"provider": "gcp", "tags": map[string]any{"team": "a"}}}}}

	app, err := cliInstall(t, pkg)
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"provider": "gcp", "tags": map[string]interface{}{"team": "a"}}, cliComponent(t, app, "crate-aws-s3").props["parameters"])
}

func TestDescribePlanPrintsCrateParameters(t *testing.T) {
	p := &Plan{Addon: "storage", Version: "2.0.0", Crates: map[string]CratePlan{
		"aws-s3": {Lines: map[string]bool{"v2": true}, Parameters: map[string]any{"provider": "gcp", "tags": map[string]any{"team": "a"}, "versioned": true}},
		"rds":    {Parameters: map[string]any{"engine": "postgres"}},
	}}
	assert.Equal(t, []string{
		"Plan for storage 2.0.0",
		`  Crates  aws-s3: line v2; parameters provider=gcp, tags={"team":"a"}, versioned=true`,
		"          rds: parameters engine=postgres",
	}, DescribePlan(p, PlanView{}))
}

// The plan is recorded where the arguments are not, so the values computed
// from them are left out.
func TestRecordPlanLeavesOutCrateParameters(t *testing.T) {
	plan := &Plan{Addon: "storage", Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v2": true}, Parameters: map[string]any{"token": "s3cr3t"}}}}
	app := &v1beta1.Application{}
	require.NoError(t, RecordPlan(app, plan))
	assert.NotContains(t, app.Annotations[AnnotationAddonPlan], "s3cr3t")
	assert.Equal(t, map[string]any{"token": "s3cr3t"}, plan.Crates["aws-s3"].Parameters, "the plan itself is unchanged")
}

// inlineCratePackage is the addon storage 2.0.0, with no metadata.cue, whose
// inline crate is files.
func inlineCratePackage(t *testing.T, files map[string]string) *InstallPackage {
	t.Helper()
	pkg := resourcesPackage("storage")
	pkg.Version = "2.0.0"
	require.NoError(t, readInlineCratesDir(pkg, mapFileReader{files: files}, itemsFor(files), ""))
	return pkg
}
