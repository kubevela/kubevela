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

package utils

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/schema"
)

func schemaComponent(namespace, name, extends, template string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: v1beta1.ComponentDefinitionSpec{
			Extends:   extends,
			Schematic: &common.Schematic{CUE: &common.CUE{Template: template}},
		},
	}
}

// The published schema is what an Application is validated against and what
// VelaUX draws a form from, so for an extending definition it has to be the
// chain's parameters, not the child's own. Compiling the child alone would fail
// outright: `$super` is declared nowhere in it.
func TestPublishedSchemaOfAnExtendingComponent(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate,
		features.EnableDefinitionInheritance, true)

	child := schemaComponent("vela-system", "tenant-webservice", "webservice", schemaChild)

	raw, err := inheritedComponentSchema(context.Background(), child)
	require.NoError(t, err)

	var doc map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &doc))

	props, ok := doc["properties"].(map[string]interface{})
	require.True(t, ok, "schema has properties: %s", raw)

	require.Contains(t, props, "tenant", "the child's own")
	require.Contains(t, props, "image", "and what it passes up")
	require.NotContains(t, props, "replicas", "the parent's parameters stay the parent's")
}

func TestPublishedSchemaOfAnExtendingTrait(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate,
		features.EnableDefinitionInheritance, true)

	child := &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant-labels", Namespace: "vela-system"},
		Spec: v1beta1.TraitDefinitionSpec{
			Extends: "base-labels",
			Schematic: &common.Schematic{CUE: &common.CUE{Template: `
$super: properties: {team: parameter.team}

parameter: {
	team:   string
	tenant: string
}
`}},
		},
	}

	raw, err := inheritedTraitSchema(context.Background(), child)
	require.NoError(t, err)

	var doc map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &doc))
	props, ok := doc["properties"].(map[string]interface{})
	require.True(t, ok, "schema has properties: %s", raw)

	require.Contains(t, props, "tenant")
	require.Contains(t, props, "team")
}

// A definition publishes the parameters it declares, so a parent that is not
// there cannot stop it. Reading the chain to publish a schema would leave a
// definition unready because something it extends had been renamed, for a
// schema that never depended on it.
func TestAMissingParentDoesNotStopTheSchemaPublishing(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate,
		features.EnableDefinitionInheritance, true)

	child := schemaComponent("vela-system", "orphan", "gone", schemaChild)

	raw, err := inheritedComponentSchema(context.Background(), child)
	require.NoError(t, err)

	var doc map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &doc))
	props, ok := doc["properties"].(map[string]interface{})
	require.True(t, ok)
	require.Contains(t, props, "tenant")
}

// An extending definition is generated with the same context as any other, so
// a parameter defaulting from a context field keeps its type.
func TestAnExtendingDefinitionDefaultingFromContextKeepsItsType(t *testing.T) {
	param := `
parameter: {
	replicas: *context.appRevisionNum | int
	ann:      context.appAnnotations
}
`
	openAPI, ui, err := inheritedSchemas(context.Background(), "tenant-webservice",
		"$super: parameter: {}\n"+param, inherit.ComponentSurface)
	require.NoError(t, err)

	want, err := schema.GenerateParameterSchemas(context.Background(), param)
	require.NoError(t, err)
	wantOpenAPI, err := json.Marshal(want.OpenAPI)
	require.NoError(t, err)
	wantUI, err := json.Marshal(want.UI)
	require.NoError(t, err)

	require.JSONEq(t, string(wantOpenAPI), string(openAPI))
	require.JSONEq(t, string(wantUI), string(ui))
}

// An extending definition whose conditions are too wide for the generator keeps its parameters
// through the same flatten fallback as any other, rather than the encoder's bare object.
func TestAnExtendingDefinitionPastTheGeneratorBudgetIsFlattened(t *testing.T) {
	var b strings.Builder
	b.WriteString("$super: parameter: {}\nparameter: {\n")
	terms := make([]string, 32)
	for i := range terms {
		fmt.Fprintf(&b, "\tb%d: bool\n", i)
		terms[i] = fmt.Sprintf("b%d", i)
	}
	fmt.Fprintf(&b, "\tif %s {x: string}\n}\n", strings.Join(terms, " && "))

	type result struct {
		openAPI, ui []byte
		err         error
	}
	done := make(chan result, 1)
	go func() {
		openAPI, ui, err := inheritedSchemas(context.Background(), "wide-child", b.String(), inherit.ComponentSurface)
		done <- result{openAPI, ui, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the schema of a wide extending definition took more than 10s")
	}
	require.NoError(t, r.err)
	var got struct {
		Properties map[string]map[string]string `json:"properties"`
		Required   []string                     `json:"required"`
	}
	require.NoError(t, json.Unmarshal(r.openAPI, &got))
	require.Equal(t, "string", got.Properties["x"]["type"], "%s", r.openAPI)
	require.NotContains(t, got.Required, "x")
	for _, term := range terms {
		require.Equal(t, "boolean", got.Properties[term]["type"])
		require.Contains(t, got.Required, term)
	}
	require.NotEmpty(t, r.ui, "a generated schema has a UI schema")
}
