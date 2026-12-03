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

package appfile

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/features"
)

const inferenceCUE = `
output: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name
	data: {
		model:   parameter.model
		storage: parameter.storageUri
	}
}
parameter: {
	model:      string
	storageUri: string
}
`

const redirectedPrefix = `type "kserve-inference" (redirected to "kserve/v1/inference"): `

func redirectedComponent(params map[string]interface{}) *Component {
	return &Component{
		Name:               "legacy",
		Type:               "kserve/v1/inference",
		Reference:          "kserve-inference",
		CapabilityCategory: types.CUECategory,
		Params:             params,
		FullTemplate:       &Template{TemplateStr: inferenceCUE, ReplacedBy: "kserve/v1/inference"},
		engine:             definition.NewWorkloadAbstractEngine("legacy"),
	}
}

func requireRedirectNamedOnce(t *testing.T, err error, prefix string) {
	t.Helper()
	require.Error(t, err)
	require.Equal(t, 1, strings.Count(err.Error(), prefix), err.Error())
}

func TestGenerateComponentManifestSaysTheTypeWasRedirected(t *testing.T) {
	cases := map[string]map[string]interface{}{
		// The template completes, and the missing value surfaces only when
		// the output is read.
		"a parameter the replacement added":         {"model": "sentiment-v3"},
		"a value the replacement types differently": {"model": 3, "storageUri": "s3://models"},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			af := &Appfile{Name: "model", Namespace: "default", app: &v1beta1.Application{}}
			_, err := af.GenerateComponentManifest(redirectedComponent(params), nil)
			requireRedirectNamedOnce(t, err, redirectedPrefix)
		})
	}
}

func TestGenerateComponentManifestSaysATraitWasRedirected(t *testing.T) {
	comp := &Component{
		Name:               "web",
		Type:               "worker",
		CapabilityCategory: types.CUECategory,
		Params:             map[string]interface{}{},
		FullTemplate: &Template{TemplateStr: `
output: {apiVersion: "v1", kind: "ConfigMap", metadata: name: context.name}
parameter: {}
`},
		engine: definition.NewWorkloadAbstractEngine("web"),
		Traits: []*Trait{{
			Name:               "scaler-next",
			Reference:          "scaler",
			CapabilityCategory: types.CUECategory,
			Params:             map[string]interface{}{},
			Template: `
outputs: sized: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "sized", data: size: parameter.size}
parameter: size: string
`,
			FullTemplate: &Template{ReplacedBy: "scaler-next"},
			engine:       definition.NewTraitAbstractEngine("scaler-next"),
		}},
	}
	af := &Appfile{Name: "app", Namespace: "default", app: &v1beta1.Application{}}
	_, err := af.GenerateComponentManifest(comp, nil)
	requireRedirectNamedOnce(t, err, `type "scaler" (redirected to "scaler-next"): `)
}

func TestValidateCUESchematicAppfileSaysTheTypeWasRedirected(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCueValidation, true)
	cases := map[string]map[string]interface{}{
		"a missing parameter": {"model": "sentiment-v3"},
		"a mistyped value":    {"model": 3, "storageUri": "s3://models"},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			af := &Appfile{Name: "model", Namespace: "default", app: &v1beta1.Application{},
				ParsedComponents: []*Component{redirectedComponent(params)}}
			err := (&Parser{}).ValidateCUESchematicAppfile(context.Background(), af)
			requireRedirectNamedOnce(t, err, redirectedPrefix)
		})
	}
}
