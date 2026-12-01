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
	"context"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const lineDef = "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: xrd\n"

// crossplaneFS is a crate with a line per Crossplane major, each deciding
// from the crate's own parameter and the cluster.
func crossplaneFS(crateExtra string) fstest.MapFS {
	return fstest.MapFS{
		"_crate.cue": {Data: []byte(`crate: "crossplane"
version: "1.0.0"
parameter: {
	major: *2 | 1 | 2
	strict?: bool
}
` + crateExtra)},
		"v1/_version.cue":         {Data: []byte("apiVersion: \"v1\"\nenabled: parameter.major == 1\n")},
		"v1/definitions/xrd.yaml": {Data: []byte(lineDef)},
		"v2/_version.cue": {Data: []byte(`apiVersion: "v2"
_served: context.cluster.kubernetesVersion.minor >= 30
enabled: parameter.major == 2 && _served
`)},
		"v2/definitions/xrd.yaml": {Data: []byte(lineDef)},
	}
}

func cluster(minor int) Cluster {
	return Cluster{KubernetesVersion: Version{Major: 1, Minor: minor, GitVersion: "v1.x"}, VelaVersion: "v1.12.0"}
}

func enabledLineNames(c *Crate) []string {
	var out []string
	for _, v := range sortedLineNames(c) {
		if c.Lines[v].Enabled {
			out = append(out, v)
		}
	}
	return out
}

func TestDecide(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		crateExtra string
		install    Install
		want       []string
		wantErr    string
	}{
		"parameter defaults apply": {install: Install{Cluster: cluster(31)}, want: []string{"v2"}},
		"a parameter picks the line": {
			install: Install{Parameters: map[string]any{"major": 1}, Cluster: cluster(31)}, want: []string{"v1"},
		},
		"a whole number decoded from JSON picks the line": {
			install: Install{Parameters: map[string]any{"major": float64(1)}, Cluster: cluster(31)}, want: []string{"v1"},
		},
		"the cluster can rule a line out": {install: Install{Cluster: cluster(29)}, want: nil},
		"the installer narrows": {
			install: Install{Cluster: cluster(31), Lines: map[string]bool{"v2": false}}, want: nil,
		},
		"the installer cannot force a line on": {
			install: Install{Cluster: cluster(31), Lines: map[string]bool{"v1": true}}, want: []string{"v2"},
		},
		"a crate-level enabled switches every line": {
			crateExtra: "enabled: context.cluster.velaVersion != \"v1.12.0\"\n",
			install:    Install{Cluster: cluster(31)}, want: nil,
		},
		"a selection naming no line is refused": {
			install: Install{Cluster: cluster(31), Lines: map[string]bool{"v3": true}},
			wantErr: `crate crossplane has no line v3`,
		},
		"a parameter outside the schema is refused": {
			install: Install{Cluster: cluster(31), Parameters: map[string]any{"major": 3}},
			wantErr: "crate crossplane parameters",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			parsed, err := ParseCrate(crossplaneFS(tc.crateExtra))
			require.NoError(t, err)
			decided, err := Decide(ctx, parsed, tc.install, nil)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, enabledLineNames(decided))
			assert.False(t, decided.NeedsDecide())
			assert.True(t, parsed.NeedsDecide(), "the parsed crate, which a fetch cache shares, is left as it was")
		})
	}
}

func TestParseCrateKeepsLiteralEnabledWithoutDecide(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["v1/_version.cue"] = &fstest.MapFile{Data: []byte("apiVersion: \"v1\"\nenabled: false\n")}
	parsed, err := ParseCrate(fsys)
	require.NoError(t, err)
	assert.False(t, parsed.Lines["v1"].Enabled)
	assert.Nil(t, parsed.Lines["v1"].Condition)
	assert.NotNil(t, parsed.Lines["v2"].Condition, "an expression waits for Decide")
	assert.True(t, parsed.NeedsDecide())
}

func TestParseCrateRefusesAConditionReadingAnUndeclaredParameter(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["v1/_version.cue"] = &fstest.MapFile{Data: []byte("apiVersion: \"v1\"\nenabled: parameter.majr == 1\n")}
	_, err := ParseCrate(fsys)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "v1/_version.cue: reads parameter.majr, which the parameters do not declare")
}

func TestParseCrateRefusesAConditionReadingTheInstaller(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["v1/_version.cue"] = &fstest.MapFile{Data: []byte("apiVersion: \"v1\"\nenabled: addon.parameter.version == \"1\"\n")}
	_, err := ParseCrate(fsys)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "may read only context, parameter; found addon")
}

func TestParseCrateReadsIdentityBesideAnImport(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["v2/_version.cue"] = &fstest.MapFile{Data: []byte(`import "vela/kube"

apiVersion: "v2"
_crd: kube.#Get & {$params: resource: {apiVersion: "apiextensions.k8s.io/v1", kind: "CustomResourceDefinition", metadata: name: "x"}}
enabled: _crd.$returns != _|_
`)}
	parsed, err := ParseCrate(fsys)
	require.NoError(t, err)
	assert.Equal(t, "v2", parsed.Lines["v2"].APIVersion)

	_, err = Decide(context.Background(), parsed, Install{Cluster: cluster(31)}, nil)
	require.Error(t, err, "an import needs a compiler")
	assert.Contains(t, err.Error(), "no compiler was given")
}

func TestParseCrateRefusesAnIdentityFieldThatIsNotALiteral(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["v1/_version.cue"] = &fstest.MapFile{Data: []byte("apiVersion: context.apiVersion\n")}
	_, err := ParseCrate(fsys)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "field apiVersion in v1/_version.cue must be a literal")
}

func TestParseCrateRefusesALineDefinitionWithItsOwnCrateIdentity(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["v1/definitions/xrd.cue"] = &fstest.MapFile{Data: []byte(`xrd: {
	type: "component"
	attributes: {crate: "other", apiVersion: "v1", workload: type: "autodetects.core.oam.dev"}
}
template: output: {}
`)}
	delete(fsys, "v1/definitions/xrd.yaml")
	_, err := ParseCrate(fsys)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "v1/definitions/xrd.cue sets crate or apiVersion; a crate's definitions take both from _crate.cue and the line")
}

func memberNames(c *Crate, line string) []string {
	var out []string
	for _, d := range c.Lines[line].Definitions {
		out = append(out, d["metadata"].(map[string]interface{})["name"].(string))
	}
	return out
}

// The installer can leave a line's member out, never add one.
func TestDecideNarrowsMembers(t *testing.T) {
	fs := crossplaneFS("")
	fs["v2/definitions/metrics.yaml"] = &fstest.MapFile{Data: []byte("apiVersion: core.oam.dev/v1beta1\nkind: TraitDefinition\nmetadata:\n  name: metrics\n")}
	parsed, err := ParseCrate(fs)
	require.NoError(t, err)

	decided, err := Decide(context.Background(), parsed, Install{Cluster: cluster(31), Definitions: map[string]bool{"v2/metrics": false, "v2/xrd": true}}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"xrd"}, memberNames(decided, "v2"))
	assert.Len(t, parsed.Lines["v2"].Definitions, 2, "the parsed crate is left as it was")

	_, err = Decide(context.Background(), parsed, Install{Cluster: cluster(31), Definitions: map[string]bool{"v2/usage": false}}, nil)
	require.Error(t, err)
	assert.Equal(t, "crate crossplane line v2 has no member usage; it has metrics, xrd", err.Error())

	_, err = Decide(context.Background(), parsed, Install{Cluster: cluster(31), Definitions: map[string]bool{"metrics": false}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "a member is selected as <line>/<name>")
}

// */<name> selects that member in every line that has it.
func TestDecideNarrowsAMemberInEveryLine(t *testing.T) {
	parsed, err := ParseCrate(crossplaneFS(""))
	require.NoError(t, err)
	decided, err := Decide(context.Background(), parsed, Install{Cluster: cluster(31), Definitions: map[string]bool{"*/xrd": false}}, nil)
	require.NoError(t, err)
	assert.Empty(t, memberNames(decided, "v1"))
	assert.Empty(t, memberNames(decided, "v2"))

	_, err = Decide(context.Background(), parsed, Install{Cluster: cluster(31), Definitions: map[string]bool{"*/usage": false}}, nil)
	require.Error(t, err)
	assert.Equal(t, "crate crossplane: no line has member usage", err.Error())
}

func TestALineExampleNeverAffectsAnInstall(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["v1/_version.cue"] = &fstest.MapFile{Data: []byte(`apiVersion: "v1"
enabled: parameter.major == 1
example: {
	parameter: major: 1
	facts: {kubernetes: "v1.31.0", featureGates: EnableCrateComponent: true}
}
`)}
	fsys["v2/_version.cue"] = &fstest.MapFile{Data: []byte(`apiVersion: "v2"
_served: context.cluster.kubernetesVersion.minor >= 30
enabled: parameter.major == 2 && _served
example: parameter: major: 2 & 3
`)}
	parsed, err := ParseCrate(fsys)
	require.NoError(t, err, "a line's example is accepted, even one only a test would find wrong")
	for name, tc := range map[string]struct {
		install Install
		want    []string
	}{
		"defaults":           {install: Install{Cluster: cluster(31)}, want: []string{"v2"}},
		"an older cluster":   {install: Install{Cluster: cluster(29)}, want: nil},
		"the other line set": {install: Install{Parameters: map[string]any{"major": 1}, Cluster: cluster(29)}, want: []string{"v1"}},
	} {
		t.Run(name, func(t *testing.T) {
			decided, err := Decide(context.Background(), parsed, tc.install, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.want, enabledLineNames(decided), "the example is read by tests only")
		})
	}
}

// A selection's "*" names every line it does not name, so an installer can
// allow some lines and leave out the rest.
func TestDecideStarNamesEveryOtherLine(t *testing.T) {
	c := &Crate{Name: "kit", Version: "1.0.0", Lines: map[string]Line{
		"v1": {APIVersion: "v1", Enabled: true}, "v2": {APIVersion: "v2", Enabled: true}, "v3": {APIVersion: "v3", Enabled: true}}}
	got, err := Decide(context.Background(), c, Install{Lines: map[string]bool{"v1": true, "v2": false, "*": false},
		Deprecated: map[string]string{"v2": "kit@0.9.0"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"v1", "v2"}, enabledLineNames(got), "v3 left out by *; v2 kept, deprecated")

	got, err = Decide(context.Background(), c, Install{Lines: map[string]bool{"v9": true, "*": false}}, nil)
	assert.Nil(t, got)
	require.Error(t, err)
	assert.Equal(t, "crate kit has no line v9; it has [v1 v2 v3]", err.Error())
}

func TestCheckParametersNamesTheField(t *testing.T) {
	parsed, err := ParseCrate(crossplaneFS(""))
	require.NoError(t, err)
	require.NoError(t, parsed.CheckParameters(map[string]any{"major": 1, "strict": true}))

	err = parsed.CheckParameters(map[string]any{"majr": 1})
	require.Error(t, err)
	assert.Equal(t, "crate crossplane parameters: majr: the crate declares no such parameter; it declares major, strict", err.Error())

	err = parsed.CheckParameters(map[string]any{"major": 3})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate crossplane parameters: major: ")

	_, err = Decide(context.Background(), parsed, Install{Parameters: map[string]any{"majr": 1}}, nil)
	assert.EqualError(t, err, "crate crossplane parameters: majr: the crate declares no such parameter; it declares major, strict")
}

// awsS3FS is a crate whose parameter schema nests structs, takes pattern
// fields and leaves one struct open.
func awsS3FS() fstest.MapFS {
	return fstest.MapFS{
		"_crate.cue": {Data: []byte(`crate: "aws-s3"
version: "1.0.0"
parameter: {
	bucket: *"data" | string
	tags?: {
		team?: string
		env:   *"dev" | string
	}
	labels?: [string]: string
	annotations?: [=~"^x-"]: string
	extra?: {
		owner?: string
		...
	}
}
`)},
		"v1/_version.cue":         {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/definitions/xrd.yaml": {Data: []byte(lineDef)},
	}
}

func TestCheckParametersFollowsTheSchema(t *testing.T) {
	parsed, err := ParseCrate(awsS3FS())
	require.NoError(t, err)

	ok := map[string]map[string]any{
		"nested field":       {"tags": map[string]any{"team": "core"}},
		"any-string pattern": {"labels": map[string]any{"app": "web", "tier": "front"}},
		"regexp pattern":     {"annotations": map[string]any{"x-owner": "core"}},
		"open struct":        {"extra": map[string]any{"owner": "core", "cost-centre": "42"}},
	}
	for name, values := range ok {
		t.Run(name, func(t *testing.T) {
			assert.NoError(t, parsed.CheckParameters(values))
		})
	}

	refused := map[string]struct {
		values map[string]any
		want   string
	}{
		"top-level": {map[string]any{"bucketPrefix": "x"},
			"crate aws-s3 parameters: bucketPrefix: the crate declares no such parameter; it declares annotations, bucket, extra, labels, tags"},
		"nested": {map[string]any{"tags": map[string]any{"teem": "core"}},
			"crate aws-s3 parameters: tags.teem: the crate declares no such parameter; it declares tags.env, tags.team"},
		"pattern not matched": {map[string]any{"annotations": map[string]any{"owner": "core"}},
			"crate aws-s3 parameters: annotations.owner: the crate declares no such parameter; it declares none"},
	}
	for name, tc := range refused {
		t.Run(name, func(t *testing.T) {
			err := parsed.CheckParameters(tc.values)
			require.Error(t, err)
			assert.Equal(t, tc.want, err.Error())
		})
	}

	err = parsed.CheckParameters(map[string]any{"tags": map[string]any{"env": 3}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate aws-s3 parameters: tags.env: ")

	decided, err := Decide(context.Background(), parsed, Install{Parameters: map[string]any{"labels": map[string]any{"app": "web"}}}, nil)
	require.NoError(t, err, "Decide checks parameters the same way")
	assert.Equal(t, []string{"v1"}, enabledLineNames(decided))
}

// A schema that is a pattern at the top level takes any name it matches.
func TestCheckParametersTopLevelPattern(t *testing.T) {
	for schema, values := range map[string]map[string]any{
		`[string]: _`:                       {"anything": 1},
		"name: string\n[=~\"^x-\"]: string": {"name": "a", "x-team": "core"},
		"name: string\n...":                 {"name": "a", "other": true},
	} {
		t.Run(schema, func(t *testing.T) {
			fsys := awsS3FS()
			fsys["_crate.cue"] = &fstest.MapFile{Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\nparameter: {\n" + schema + "\n}\n")}
			parsed, err := ParseCrate(fsys)
			require.NoError(t, err)
			assert.NoError(t, parsed.CheckParameters(values))
		})
	}
	fsys := awsS3FS()
	fsys["_crate.cue"] = &fstest.MapFile{Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\nparameter: {\nname: string\n[=~\"^x-\"]: string\n}\n")}
	parsed, err := ParseCrate(fsys)
	require.NoError(t, err)
	assert.EqualError(t, parsed.CheckParameters(map[string]any{"name": "a", "team": "core"}),
		"crate kit parameters: team: the crate declares no such parameter; it declares name")
}

func TestCheckParametersInListElements(t *testing.T) {
	fsys := awsS3FS()
	fsys["_crate.cue"] = &fstest.MapFile{Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\nparameter: rules?: [...{port: int}]\n")}
	parsed, err := ParseCrate(fsys)
	require.NoError(t, err)
	require.NoError(t, parsed.CheckParameters(map[string]any{"rules": []any{map[string]any{"port": 80}}}))
	assert.EqualError(t, parsed.CheckParameters(map[string]any{"rules": []any{map[string]any{"port": 80, "proto": "tcp"}}}),
		"crate kit parameters: rules.0.proto: the crate declares no such parameter; it declares rules.0.port")
}
