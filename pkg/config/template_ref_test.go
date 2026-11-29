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

package config

import (
	"os"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

const (
	configAPITypesFile = "../../apis/config.oam.dev/v1alpha1/config_types.go"
	configCRDChartFile = "../../charts/vela-core/crds/config.oam.dev_configs.yaml"
)

// markerRule reads the CEL rule markers of the Config API types. controller-gen copies them
// into the chart CRD, so the two have to agree for the shipped rule to be the reviewed one.
var markerRule = regexp.MustCompile(`\+kubebuilder:validation:XValidation:rule="([^"]+)",message="([^"]+)"`)

// The Config CRD carries the rule as generated from the marker on the Config type; the chart is
// what users apply, so a marker change that was not regenerated into the chart, or a hand edit of
// the chart, shows here.
func TestTemplateRefRuleIsInTheConfigCRD(t *testing.T) {
	data, err := os.ReadFile(configCRDChartFile)
	require.NoError(t, err)

	var crd apiextensionsv1.CustomResourceDefinition
	require.NoError(t, yaml.Unmarshal(data, &crd))
	require.Len(t, crd.Spec.Versions, 1)
	require.NotNil(t, crd.Spec.Versions[0].Schema)

	// The rule is on the object, not on spec: a transition rule on an optional field is skipped
	// when an update sets or unsets that field, so on spec it would miss a Config stored without
	// spec gaining a spec.templateRef.
	root := crd.Spec.Versions[0].Schema.OpenAPIV3Schema
	require.Len(t, root.XValidations, 1)
	require.Empty(t, root.Properties["spec"].XValidations,
		"a rule on spec is skipped when an update sets or unsets spec")

	src, err := os.ReadFile(configAPITypesFile)
	require.NoError(t, err)
	markers := markerRule.FindAllStringSubmatch(string(src), -1)
	require.Len(t, markers, 1, "expected exactly one CEL rule marker in the Config API types")

	require.Equal(t, markers[0][1], root.XValidations[0].Rule,
		"the chart CRD rule is stale: run `make manifests` after changing the marker")
	require.Equal(t, markers[0][2], root.XValidations[0].Message,
		"the chart CRD message is stale: run `make manifests` after changing the marker")
	require.Equal(t, TemplateRefImmutableMessage, root.XValidations[0].Message)
}
