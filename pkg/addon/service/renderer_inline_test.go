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

package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/addon/service/api"
	"github.com/oam-dev/kubevela/pkg/crate"
	cratesvc "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/features"
)

const inlineBucketDefinition = `apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: bucket
spec:
  workload:
    definition:
      apiVersion: v1
      kind: ConfigMap
  schematic:
    cue:
      template: |-
        output: {
        	apiVersion: "v1"
        	kind:       "ConfigMap"
        	metadata: name: context.name
        	data: {}
        }
        parameter: {}
`

func parsedInlineCrate(t *testing.T, name string) *crate.Crate {
	t.Helper()
	parsed, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte(`crate: "` + name + `"` + "\nversion: \"0.1.0\""),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": []byte(inlineBucketDefinition),
	})
	require.NoError(t, err)
	return parsed
}

func renderWith(t *testing.T, pkg pkgaddon.InstallPackage) (map[string]interface{}, error) {
	t.Helper()
	return renderInNamespace(t, pkg, "")
}

// renderInNamespace renders pkg as if a type: addon component in an
// Application in namespace had asked for it.
func renderInNamespace(t *testing.T, pkg pkgaddon.InstallPackage, namespace string) (map[string]interface{}, error) {
	t.Helper()
	pkg.Meta = pkgaddon.Meta{Name: "inline-addon", Version: "1.0.0"}
	r := &rendererImpl{
		cli:       fakeClientWithRegistry(t),
		clusterFn: func() (crate.Cluster, error) { return crate.Cluster{VelaVersion: "v1.12.0"}, nil },
		findPackagesFn: func(_ context.Context, _ client.Client, _, _ []string) ([]*pkgaddon.WholeAddonPackage, error) {
			return []*pkgaddon.WholeAddonPackage{{InstallPackage: pkg, RegistryName: "fixture"}}, nil
		},
	}
	res, err := r.resolveAndRender(context.Background(), api.AddonRequest{Name: "inline-addon", SkipVersionValidate: true, Namespace: namespace})
	if err != nil {
		return nil, err
	}
	return res.Application, nil
}

func componentsByName(t *testing.T, app map[string]interface{}) map[string]map[string]interface{} {
	t.Helper()
	spec, ok := app["spec"].(map[string]interface{})
	require.True(t, ok)
	comps, ok := spec["components"].([]interface{})
	require.True(t, ok)
	out := map[string]map[string]interface{}{}
	for _, item := range comps {
		c, ok := item.(map[string]interface{})
		require.True(t, ok)
		out[c["name"].(string)] = c
	}
	return out
}

func TestResolveAndRenderEmitsInlineCrateAsK8sObjectsComponent(t *testing.T) {
	app, err := renderWith(t, pkgaddon.InstallPackage{
		AppTemplate:   &v1beta1.Application{},
		YAMLTemplates: []pkgaddon.ElementFile{{Name: "crd.yaml", Data: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: crd-stand-in\n"}},
		InlineCrates:  []*crate.Crate{parsedInlineCrate(t, "aws-s3")},
	})
	require.NoError(t, err)

	comps := componentsByName(t, app)
	c, ok := comps["crate-aws-s3"]
	require.True(t, ok, "inline crate component must be present")
	assert.Equal(t, "k8s-objects", c["type"])
	assert.Contains(t, c["dependsOn"], "inline-addon-resources")

	objs := c["properties"].(map[string]interface{})["objects"].([]interface{})
	require.Len(t, objs, 1)
	owned := objs[0].(map[string]interface{})
	assert.Equal(t, "Application", owned["kind"])
	assert.Equal(t, "crate-aws-s3", owned["metadata"].(map[string]interface{})["name"])
	assert.Equal(t, "vela-system", owned["metadata"].(map[string]interface{})["namespace"])
}

// An addon component installs its inline crates with EnableCrateComponent
// off; only a user's type: crate component needs the gate.
func TestResolveAndRenderInlineCrateIgnoresCrateComponentGate(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate,
		features.EnableCrateComponent, false)
	app, err := renderWith(t, pkgaddon.InstallPackage{
		AppTemplate:  &v1beta1.Application{},
		InlineCrates: []*crate.Crate{parsedInlineCrate(t, "aws-s3")},
	})
	require.NoError(t, err)
	c, ok := componentsByName(t, app)["crate-aws-s3"]
	require.True(t, ok, "inline crate component must be present")
	assert.Equal(t, "k8s-objects", c["type"])
}

// An inline crate's requirements are checked against the hub before it
// renders.
func TestResolveAndRenderInlineCrateChecksRequirements(t *testing.T) {
	c := parsedInlineCrate(t, "aws-s3")
	c.Requirements = crate.Requirements{FeatureGates: []string{"EnableTimeTravel"}}
	_, err := renderWith(t, pkgaddon.InstallPackage{
		AppTemplate:  &v1beta1.Application{},
		InlineCrates: []*crate.Crate{c},
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, crate.ErrRequirementNotMet))
	assert.Contains(t, err.Error(), "crate aws-s3 needs the feature gate EnableTimeTravel")
}

func TestResolveAndRenderInlineCrateDependsOnAddonAuxiliaries(t *testing.T) {
	cueTemplate := `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	metadata: {
		name:      "inline-addon"
		namespace: "vela-system"
	}
	spec: components: []
}
outputs: crossplaneProvider: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: {
		name:      "crossplane-provider-stand-in"
		namespace: "vela-system"
	}
}`
	app, err := renderWith(t, pkgaddon.InstallPackage{
		AppCueTemplate: pkgaddon.ElementFile{Data: cueTemplate},
		InlineCrates:   []*crate.Crate{parsedInlineCrate(t, "aws-s3")},
	})
	require.NoError(t, err)

	comps := componentsByName(t, app)
	require.Contains(t, comps, "addon-auxiliaries")
	require.Contains(t, comps, "crate-aws-s3")
	assert.Contains(t, comps["crate-aws-s3"]["dependsOn"], "addon-auxiliaries")
}

func TestResolveAndRenderInlineAndImportedCratesCoexist(t *testing.T) {
	app, err := renderWith(t, pkgaddon.InstallPackage{
		AppTemplate:  &v1beta1.Application{},
		InlineCrates: []*crate.Crate{parsedInlineCrate(t, "aws-s3")},
		Imports:      []pkgaddon.CrateImport{{Crate: "aws-efs", Enabled: true, Registry: "oam-crates"}},
	})
	require.NoError(t, err)

	comps := componentsByName(t, app)
	assert.Equal(t, "k8s-objects", comps["crate-aws-s3"]["type"])
	assert.Equal(t, "crate", comps["crate-aws-efs"]["type"])
}

func TestResolveAndRenderInlineCrateCollisions(t *testing.T) {
	handWritten := common2.ApplicationComponent{
		Name:       "aws-s3",
		Type:       "crate",
		Properties: &runtime.RawExtension{Raw: []byte(`{}`)},
	}
	tests := map[string]struct {
		pkg  pkgaddon.InstallPackage
		want []string
	}{
		"inline vs import": {
			pkg: pkgaddon.InstallPackage{
				AppTemplate:  &v1beta1.Application{},
				InlineCrates: []*crate.Crate{parsedInlineCrate(t, "aws-s3")},
				Imports:      []pkgaddon.CrateImport{{Crate: "aws-s3", Enabled: true}},
			},
			want: []string{`"aws-s3"`, "crates/_imports.cue", "crates/aws-s3"},
		},
		"inline vs hand-written": {
			pkg: pkgaddon.InstallPackage{
				AppTemplate:  &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common2.ApplicationComponent{handWritten}}},
				InlineCrates: []*crate.Crate{parsedInlineCrate(t, "aws-s3")},
			},
			want: []string{`"aws-s3"`, "hand-written", "crates/aws-s3"},
		},
		"hand-written vs import": {
			pkg: pkgaddon.InstallPackage{
				AppTemplate: &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common2.ApplicationComponent{handWritten}}},
				Imports:     []pkgaddon.CrateImport{{Crate: "aws-s3", Enabled: true}},
			},
			want: []string{`"aws-s3"`, "hand-written", "crates/_imports.cue"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := renderWith(t, tc.pkg)
			require.Error(t, err)
			for _, s := range tc.want {
				assert.Contains(t, err.Error(), s)
			}
		})
	}
}

func TestResolveAndRenderWithoutInlineCratesAddsNoCrateComponents(t *testing.T) {
	app, err := renderWith(t, pkgaddon.InstallPackage{
		AppTemplate:   &v1beta1.Application{},
		YAMLTemplates: []pkgaddon.ElementFile{{Name: "crd.yaml", Data: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: crd-stand-in\n"}},
	})
	require.NoError(t, err)
	for name, c := range componentsByName(t, app) {
		assert.NotEqual(t, "crate", c["type"], name)
		assert.NotContains(t, name, "aws-")
	}
}

// definitionNamespaces returns the namespace of every ComponentDefinition the
// owned crate Application rendered for an inline crate component carries.
func definitionNamespaces(t *testing.T, comp map[string]interface{}) []string {
	t.Helper()
	objs := comp["properties"].(map[string]interface{})["objects"].([]interface{})
	require.Len(t, objs, 1)
	owned := objs[0].(map[string]interface{})
	var namespaces []string
	for _, item := range owned["spec"].(map[string]interface{})["components"].([]interface{}) {
		props, ok := item.(map[string]interface{})["properties"].(map[string]interface{})
		if !ok {
			continue
		}
		tierObjs, _ := props["objects"].([]interface{})
		for _, o := range tierObjs {
			obj := o.(map[string]interface{})
			if obj["kind"] == "ComponentDefinition" {
				namespaces = append(namespaces, obj["metadata"].(map[string]interface{})["namespace"].(string))
			}
		}
	}
	return namespaces
}

func TestResolveAndRenderInlineCrateDefinitionsFollowTheInstallingNamespace(t *testing.T) {
	app, err := renderInNamespace(t, pkgaddon.InstallPackage{
		AppTemplate:  &v1beta1.Application{},
		InlineCrates: []*crate.Crate{parsedInlineCrate(t, "aws-s3")},
	}, "kit-tenant")
	require.NoError(t, err)

	c := componentsByName(t, app)["crate-aws-s3"]
	require.NotNil(t, c, "inline crate component must be present")
	assert.Equal(t, []string{"kit-tenant"}, definitionNamespaces(t, c),
		"an inline crate's definitions install into the addon's own installing namespace, the same as an external import")
	owned := c["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
	assert.Equal(t, "vela-system", owned["metadata"].(map[string]interface{})["namespace"],
		"the owned crate Application itself still always stays in vela-system, independent of where its definitions install")
}

func TestResolveAndRenderInlineCrateWithoutANamespaceUsesVelaSystem(t *testing.T) {
	app, err := renderWith(t, pkgaddon.InstallPackage{
		AppTemplate:  &v1beta1.Application{},
		InlineCrates: []*crate.Crate{parsedInlineCrate(t, "aws-s3")},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"vela-system"}, definitionNamespaces(t, componentsByName(t, app)["crate-aws-s3"]))
}

// An inline crate installs only the members the addon's plan selects.
func TestAnInlineCrateInstallsWhatThePlanSelects(t *testing.T) {
	parsed, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte("crate: \"aws\"\nversion: \"0.1.0\""),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": []byte(inlineBucketDefinition),
		"v1/definitions/queue.yaml":  []byte(strings.Replace(inlineBucketDefinition, "name: bucket", "name: queue", 1)),
	})
	require.NoError(t, err)
	params := "parameter: {queues: *false | bool}\n"
	pkg := pkgaddon.InstallPackage{
		Parameters:   params,
		AppTemplate:  &v1beta1.Application{},
		InlineCrates: []*crate.Crate{parsed},
	}
	pkg.Meta = pkgaddon.Meta{Name: "inline-addon", Version: "1.0.0"}
	pkg.Conditions, err = pkgaddon.ParseConditions("inline-addon", `scenarios: queues: {label: "Queues", when: parameter.queues, example: parameter: queues: true}
definitions: [{name: "aws/v1/queue", scenario: "queues"}]`, params)
	require.NoError(t, err)
	r := &rendererImpl{clusterFn: icHub,
		cli: fakeClientWithRegistry(t),
		findPackagesFn: func(_ context.Context, _ client.Client, _, _ []string) ([]*pkgaddon.WholeAddonPackage, error) {
			return []*pkgaddon.WholeAddonPackage{{InstallPackage: pkg, RegistryName: "fixture"}}, nil
		},
	}
	render := func(queues bool) string {
		res, err := r.resolveAndRender(context.Background(), api.AddonRequest{Name: "inline-addon", SkipVersionValidate: true,
			Properties: map[string]interface{}{"queues": queues}})
		require.NoError(t, err)
		b, err := json.Marshal(componentsByName(t, res.Application)["crate-aws"])
		require.NoError(t, err)
		return string(b)
	}
	off := render(false)
	assert.Contains(t, off, `"bucket"`)
	assert.NotContains(t, off, `"queue"`)
	assert.Contains(t, render(true), `"queue"`)
}
