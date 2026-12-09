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

package schema

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	uischema "github.com/oam-dev/kubevela/pkg/utils/schema"
)

func generate(t *testing.T, src string) *ParameterSchemas {
	t.Helper()
	ps, err := GenerateParameterSchemas(context.Background(), src)
	require.NoError(t, err)
	return ps
}

func uiParam(t *testing.T, ps uischema.UISchema, key string) *uischema.UIParameter {
	t.Helper()
	for _, p := range ps {
		if p.JSONKey == key {
			return p
		}
	}
	t.Fatalf("no UI parameter %q", key)
	return nil
}

func TestGenerateConditionalFields(t *testing.T) {
	ps := generate(t, `parameter: {
	type: "something" | "other" | "third"
	if type == "something" { key: string }
	if type != "something" { aDifferentKey: string }
}`)
	assert.Equal(t, "Select", uiParam(t, ps.UI, "type").UIType)
	assert.Equal(t, []uischema.Condition{{JSONKey: "type", Value: "something"}}, uiParam(t, ps.UI, "key").Conditions)
	assert.Equal(t, []uischema.Condition{{JSONKey: "type", Op: "in", Value: []any{"other", "third"}}},
		uiParam(t, ps.UI, "aDifferentKey").Conditions)

	assert.Equal(t, []string{"type"}, ps.OpenAPI.Required)
	require.NotNil(t, ps.OpenAPI.Discriminator)
	assert.Equal(t, "type", ps.OpenAPI.Discriminator.PropertyName)
	require.Len(t, ps.OpenAPI.OneOf, 3)
	assert.Equal(t, []string{"key"}, ps.OpenAPI.OneOf[0].Value.Required)
	assert.Equal(t, []string{"aDifferentKey"}, ps.OpenAPI.OneOf[1].Value.Required)
}

func TestGenerateNestedAndBoolConditions(t *testing.T) {
	ps := generate(t, `parameter: {
	enabled: *false | bool
	if enabled { port: *80 | int }
	storage: {
		kind: "pvc" | "emptyDir"
		if kind == "pvc" { size: string }
	}
}`)
	assert.Equal(t, []uischema.Condition{{JSONKey: "enabled", Value: true}}, uiParam(t, ps.UI, "port").Conditions)
	storage := uiParam(t, ps.UI, "storage")
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "pvc"}}, uiParam(t, storage.SubParameters, "size").Conditions)
}

func TestGenerateRecursiveDefinition(t *testing.T) {
	ps := generate(t, "#T: {n?: #T, v?: string}\nparameter: a: #T")
	n := ps.OpenAPI.Properties["a"].Value.Properties["n"].Value
	require.NotNil(t, n.AdditionalProperties.Has)
	assert.True(t, *n.AdditionalProperties.Has)
}

func TestGenerateShapesTheEncoderRejects(t *testing.T) {
	ps := generate(t, `
import "list"

#Port: {
	// +usage=Container port
	port:     int & >=1 & <=65535
	protocol: *"TCP" | "UDP"
}
parameter: {
	replicas: *1 | int & >=1
	level:    *2 | 1 | 3
	ne:       int & !=0
	either:   string | int
	ports:    *[{port: 80}] | [...#Port]
	items:    [...string] & list.MinItems(1)
}`)
	replicas := ps.OpenAPI.Properties["replicas"].Value
	assert.Equal(t, int64(1), replicas.Default)
	assert.Equal(t, 1.0, *replicas.Min)
	assert.NotContains(t, ps.OpenAPI.Required, "replicas", "a defaulted field need not be supplied")

	assert.Equal(t, "Select", uiParam(t, ps.UI, "level").UIType)
	assert.Equal(t, []any{int64(0)}, ps.OpenAPI.Properties["ne"].Value.Not.Value.Enum)
	for _, b := range ps.OpenAPI.Properties["either"].Value.OneOf {
		assert.NotNil(t, b.Value.Type)
	}
	ports := ps.OpenAPI.Properties["ports"].Value
	assert.Equal(t, []any{map[string]any{"port": int64(80)}}, ports.Default)
	assert.Equal(t, "Container port", ports.Items.Value.Properties["port"].Value.Description)
	assert.Equal(t, uint64(1), ps.OpenAPI.Properties["items"].Value.MinItems)
	assert.Equal(t, "Strings", uiParam(t, ps.UI, "items").UIType)
}

func TestGenerateForbiddenField(t *testing.T) {
	ps := generate(t, `
parameter: values?: {
	// +usage=keep the default name
	nameOverride?:     error("nameOverride is not supported: the addon health check needs the default Deployment name")
	fullnameOverride?: _|_
	replicas?:         *1 | int
}`)
	values := ps.OpenAPI.Properties["values"].Value
	assert.NotContains(t, values.Required, "nameOverride")
	assert.NotContains(t, values.Required, "fullnameOverride")

	name := values.Properties["nameOverride"].Value
	require.NotNil(t, name.Not)
	require.NotNil(t, name.Not.Value)
	assert.True(t, name.Not.Value.IsEmpty())
	assert.Nil(t, name.Type)
	assert.Equal(t, "nameOverride is not supported: the addon health check needs the default Deployment name", name.Description)
	raw, err := json.Marshal(name)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"not":{}`)

	full := values.Properties["fullnameOverride"].Value
	require.NotNil(t, full.Not)
	assert.True(t, full.Not.Value.IsEmpty())
	assert.Equal(t, "explicit error (_|_ literal) in source", full.Description)

	assert.Equal(t, int64(1), values.Properties["replicas"].Value.Default)
	assert.NoError(t, values.VisitJSON(map[string]any{"replicas": int64(1)}))

	var keys []string
	for _, p := range uiParam(t, ps.UI, "values").SubParameters {
		keys = append(keys, p.JSONKey)
	}
	assert.Equal(t, []string{"replicas"}, keys)
}

func TestGenerateForbiddenFieldInCondition(t *testing.T) {
	ps := generate(t, `
parameter: {
	type: "a" | "b"
	if type == "a" {
		nameOverride?: error("nameOverride is not supported")
		fullnameOverride?: _|_
	}
	replicas?: *1 | int
}`)
	name := ps.OpenAPI.Properties["nameOverride"].Value
	require.NotNil(t, name.Not)
	assert.True(t, name.Not.Value.IsEmpty())
	assert.Equal(t, "nameOverride is not supported", name.Description)
	full := ps.OpenAPI.Properties["fullnameOverride"].Value
	require.NotNil(t, full.Not)
	assert.True(t, full.Not.Value.IsEmpty())
	keys := uiKeys(ps.UI)
	assert.NotContains(t, keys, "nameOverride")
	assert.NotContains(t, keys, "fullnameOverride")
	assert.Contains(t, keys, "replicas")
	assert.Contains(t, keys, "type")
}

func TestGenerateForbiddenFieldMessage(t *testing.T) {
	ps := generate(t, `
msg: "computed"
parameter: {
	paren?: (error("paren"))
	via?:   error(msg)
	kept?:  string
}`)
	assert.Equal(t, "paren", ps.OpenAPI.Properties["paren"].Value.Description)
	assert.Equal(t, "computed", ps.OpenAPI.Properties["via"].Value.Description)
	require.NotNil(t, ps.OpenAPI.Properties["paren"].Value.Not)
	assert.Equal(t, []string{"kept"}, uiKeys(ps.UI))
}

func TestGenerateForbiddenConjunction(t *testing.T) {
	ps := generate(t, `
parameter: {
	nameOverride?: error("nameOverride is not supported") & string
	fullnameOverride?: _|_ & string
	kept?: string & =~"^[a-z]+$"
	type: "a" | "b"
	if type == "a" {
		hidden?: (error("hidden") & string)
	}
}`)
	name := ps.OpenAPI.Properties["nameOverride"].Value
	require.NotNil(t, name.Not)
	assert.True(t, name.Not.Value.IsEmpty())
	assert.Equal(t, "nameOverride is not supported", name.Description)
	full := ps.OpenAPI.Properties["fullnameOverride"].Value
	require.NotNil(t, full.Not)
	assert.True(t, full.Not.Value.IsEmpty())
	hidden := ps.OpenAPI.Properties["hidden"].Value
	require.NotNil(t, hidden.Not)
	assert.Equal(t, "hidden", hidden.Description)
	assert.Nil(t, ps.OpenAPI.Properties["kept"].Value.Not)
	keys := uiKeys(ps.UI)
	assert.Equal(t, []string{"kept", "type"}, keys)
}

func TestGenerateConflictIsNotForbidden(t *testing.T) {
	_, err := GenerateParameterSchemas(context.Background(), `parameter: {ns: int & "x"}`)
	require.Error(t, err)

	ps := generate(t, `parameter: {bad?: int & "x", ok?: string}`)
	assert.Nil(t, ps.OpenAPI.Properties["bad"].Value.Not)
	assert.Equal(t, []string{"bad", "ok"}, uiKeys(ps.UI))
}

func uiKeys(ps uischema.UISchema) []string {
	var keys []string
	for _, p := range ps {
		keys = append(keys, p.JSONKey)
	}
	return keys
}

func TestGenerateDeclarationOrder(t *testing.T) {
	ps := generate(t, `parameter: {zeta: string, alpha?: int, mid: *true | bool}`)
	var keys []string
	for _, p := range ps.UI {
		keys = append(keys, p.JSONKey)
	}
	assert.Equal(t, []string{"zeta", "alpha", "mid"}, keys)
}

func TestGenerateDefaultedAndMultipleDiscriminators(t *testing.T) {
	ps := generate(t, `parameter: {
	image: string
	type: *"something" | "other" | "third"
	if type == "something" { key: string }
	if type != "something" { aDifferentKey: string }
	metrics: *false | bool
	if metrics { metricsPort: *9090 | int }
	ports: [...int]
}`)
	var keys []string
	for _, p := range ps.UI {
		keys = append(keys, p.JSONKey)
	}
	assert.Equal(t, []string{"image", "type", "key", "aDifferentKey", "metrics", "metricsPort", "ports"}, keys)
	assert.Equal(t, []uischema.Condition{{JSONKey: "type", Value: "something"}}, uiParam(t, ps.UI, "key").Conditions,
		"a field of the default branch is still conditional")
	assert.Equal(t, []uischema.Condition{{JSONKey: "metrics", Value: true}}, uiParam(t, ps.UI, "metricsPort").Conditions)
	assert.Len(t, ps.OpenAPI.AllOf, 2)
}

func conditionsOf(t *testing.T, ps uischema.UISchema, path ...string) []uischema.Condition {
	t.Helper()
	p := uiParam(t, ps, path[0])
	for _, key := range path[1:] {
		p = uiParam(t, p.SubParameters, key)
	}
	return p.Conditions
}

func TestGenerateNestedConditions(t *testing.T) {
	cases := map[string]struct {
		src  string
		path []string
		want []uischema.Condition
	}{
		"inside a list item": {
			src:  `parameter: ports: [...{type: "a" | "b", if type == "a" {x: string}}]`,
			path: []string{"ports", "x"},
			want: []uischema.Condition{{JSONKey: "type", Value: "a"}},
		},
		"on a field of the enclosing object": {
			src:  `parameter: {mode: "simple" | "advanced", storage: {size: string, if mode == "advanced" {iops: int}}}`,
			path: []string{"storage", "iops"},
			want: []uischema.Condition{{JSONKey: "../mode", Value: "advanced"}},
		},
		"on a field of a child object": {
			src:  `parameter: {storage: {kind: "pvc" | "emptyDir"}, if storage.kind == "pvc" {pvcName: string}}`,
			path: []string{"pvcName"},
			want: []uischema.Condition{{JSONKey: "storage.kind", Value: "pvc"}},
		},
		"inside another condition": {
			src:  `parameter: {type: "x" | "y", if type == "x" {mode: "a" | "b", if mode == "a" {deep: string}}}`,
			path: []string{"deep"},
			want: []uischema.Condition{{JSONKey: "type", Value: "x"}, {JSONKey: "mode", Value: "a"}},
		},
		"on a field being set": {
			src:  `parameter: {tls?: {secret: string}, if tls != _|_ {port: *443 | int}}`,
			path: []string{"port"},
			want: []uischema.Condition{{JSONKey: "tls", Op: "!=", Value: nil}},
		},
		"in a definition used as a field": {
			src:  "#S: {kind: \"pvc\" | \"e\", if kind == \"pvc\" {size: string}}\nparameter: primary: #S",
			path: []string{"primary", "size"},
			want: []uischema.Condition{{JSONKey: "kind", Value: "pvc"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, conditionsOf(t, generate(t, tc.src).UI, tc.path...))
		})
	}
}

func TestGenerateSameNameDifferentShapes(t *testing.T) {
	ps := generate(t, `parameter: {type: "a" | "b", if type == "a" {v: string}, if type == "b" {v: int}}`)
	var shapes []string
	for _, p := range ps.UI {
		if p.JSONKey == "v" {
			shapes = append(shapes, p.UIType)
		}
	}
	assert.Equal(t, []string{"Input", "Number"}, shapes)
	assert.Len(t, ps.OpenAPI.Properties["v"].Value.OneOf, 2)
}

func TestGenerateConditionalFieldOrder(t *testing.T) {
	ps := generate(t, `parameter: {kind: "pvc" | "e", if kind == "pvc" {size: string, class?: string, zone?: string}}`)
	var keys []string
	for _, p := range ps.UI {
		keys = append(keys, p.JSONKey)
	}
	assert.Equal(t, []string{"kind", "size", "class", "zone"}, keys)
}

func TestGenerateRejectsInvalidParameter(t *testing.T) {
	_, err := GenerateParameterSchemas(context.Background(), `parameter: example: *"default"`)
	assert.Error(t, err)
}

func TestGenerateShapeDescriptions(t *testing.T) {
	ps := generate(t, `parameter: {
	probe: "http" | *"exec"
	if probe == "http" {
		// +usage=URL path to probe
		target: *"/healthz" | string
	}
	if probe == "exec" {
		// +usage=Command to run
		target: [...string]
	}
}`)
	got := map[string]string{}
	for _, p := range ps.UI {
		if p.JSONKey == "target" {
			got[p.UIType] = p.Description
		}
	}
	assert.Equal(t, map[string]string{"Input": "URL path to probe", "Strings": "Command to run"}, got)
}

func TestGenerateUIHints(t *testing.T) {
	ps := generate(t, `parameter: {
	// +usage=Container image
	// +ui:placeholder=nginx:1.25
	// +ui:colSpan=12
	image: string
	// +ui:type=Password
	// +ui:label=Access token
	token: string
	// +ui:advanced
	debug: *false | bool
	// +ignore
	cliOnly?: string
	// +ui:hidden
	secret?: string
	// +ui:order=0
	name: string
	// +usage=Ports to expose
	// +ui:format=table
	// +ui:rowKey=name
	ports: [...{name: string, port: int}]
	// +ui:unknownHint=ignored
	extra?: string
}`)
	var keys []string
	for _, p := range ps.UI {
		keys = append(keys, p.JSONKey)
	}
	assert.Equal(t, "name", keys[0], "an explicit order goes ahead of declaration order")

	image := uiParam(t, ps.UI, "image")
	assert.Equal(t, "Container image", image.Description, "hint lines are not part of the description")
	assert.Equal(t, &uischema.Style{ColSpan: 12, Placeholder: "nginx:1.25"}, image.Style)

	token := uiParam(t, ps.UI, "token")
	assert.Equal(t, "Password", token.UIType)
	assert.Equal(t, "Access token", token.Label)

	assert.True(t, uiParam(t, ps.UI, "debug").Style.Advanced)
	assert.Nil(t, uiParam(t, ps.UI, "cliOnly").Disable, "+ignore hides a field from the CLI, not the UI")
	assert.True(t, *uiParam(t, ps.UI, "secret").Disable)
	assert.Equal(t, &uischema.Style{Format: "table", RowKey: "name"}, uiParam(t, ps.UI, "ports").Style)
	assert.Nil(t, uiParam(t, ps.UI, "extra").Style)

	assert.Equal(t, UIHints{Format: "table", RowKey: "name"}, ps.OpenAPI.Properties["ports"].Value.Extensions[ExtensionUI])
}

func TestGenerateSuggestions(t *testing.T) {
	ps := generate(t, `parameter: {
	lang: "go" | "java" | string
	// +ui:suggest=eu-west-1, us-east-1
	region: string
}`)
	lang := uiParam(t, ps.UI, "lang")
	assert.Equal(t, "Suggest", lang.UIType)
	assert.Len(t, lang.Validate.Options, 2)
	region := uiParam(t, ps.UI, "region")
	assert.Equal(t, "Suggest", region.UIType)
	assert.Equal(t, "us-east-1", region.Validate.Options[1].Value)
}

func TestGenerateEmptyEnumLabel(t *testing.T) {
	ps := generate(t, `parameter: {
	medium: *"" | "Memory"
	format: *"json" | "text" | ""
}`)
	medium := uiParam(t, ps.UI, "medium").Validate.Options
	require.Len(t, medium, 2)
	assert.Equal(t, uischema.Option{Label: "Default", Value: ""}, medium[0], "an empty choice that is the default reads Default")
	assert.Equal(t, "Memory", medium[1].Label)
	format := uiParam(t, ps.UI, "format").Validate.Options
	require.Len(t, format, 3)
	assert.Equal(t, uischema.Option{Label: "(empty)", Value: ""}, format[2], "an empty choice that is not the default reads (empty)")
}

func TestGenerateStructMap(t *testing.T) {
	ps := generate(t, `parameter: sidecars: [string]: {image: string, cpu?: string}`)
	p := uiParam(t, ps.UI, "sidecars")
	assert.Equal(t, "StructMap", p.UIType)
	assert.Len(t, p.SubParameters, 2)
}

func TestGenerateConditionsAcrossCollections(t *testing.T) {
	ps := generate(t, `parameter: {
	mode: "simple" | "advanced"
	ports: *[{port: 80}] | [...{port: int, if mode == "advanced" {appProtocol?: string}}]
	deep: {a: {b: {kind: "x" | "y"}}}
	if deep.a.b.kind == "x" {note: string}
}`)
	assert.Equal(t, []uischema.Condition{{JSONKey: "../mode", Value: "advanced"}},
		conditionsOf(t, ps.UI, "ports", "appProtocol"))
	assert.Equal(t, []uischema.Condition{{JSONKey: "deep.a.b.kind", Value: "x"}}, conditionsOf(t, ps.UI, "note"))
}

func TestGenerateParameterSchemasAt(t *testing.T) {
	ps, err := GenerateParameterSchemasAt(context.Background(), `
metadata: name: "demo"
template: parameter: {
	kind: "token" | "basic"
	if kind == "token" {
		// +usage=Access token
		token: string
	}
	if kind == "basic" {
		// +usage=User name
		user: string
	}
}
`, "template")
	require.NoError(t, err)
	assert.Equal(t, "Access token", uiParam(t, ps.UI, "token").Description)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "basic"}}, uiParam(t, ps.UI, "user").Conditions)
}

func TestPlaceByOrder(t *testing.T) {
	two, zero, nine := 2, 0, 9
	fields := []*Field{{Name: "a"}, {Name: "b", UI: UIHints{Order: &two}}, {Name: "c"}, {Name: "d", UI: UIHints{Order: &zero}}, {Name: "e", UI: UIHints{Order: &nine}}}
	var names []string
	for _, f := range placeByOrder(fields) {
		names = append(names, f.Name)
	}
	assert.Equal(t, []string{"d", "a", "b", "c", "e"}, names)
}

func TestGenerateConditionInsideDefaultedList(t *testing.T) {
	ps := generate(t, `parameter: ports: *[{type: "a", x: "1"}] | [...{type: "a" | "b", if type == "a" {x: string}, if type == "b" {y: int}}]`)
	assert.Equal(t, []uischema.Condition{{JSONKey: "type", Value: "b"}}, conditionsOf(t, ps.UI, "ports", "y"))
}

func TestGeneratePatterns(t *testing.T) {
	ps := generate(t, `
import "strings"

#Name: string & =~"^[a-z]+$"
parameter: {
	plain:  string & =~"^[a-z]+$"
	either: =~"^a" | =~"^b" | "exact.value"
	open:   =~"^a" | string
	viaDef: #Name & strings.MaxRunes(5)
	items: [...string & =~"^[0-9]+$"]
}`)
	pattern := func(key string) string { return ps.OpenAPI.Properties[key].Value.Pattern }
	assert.Equal(t, "^[a-z]+$", pattern("plain"))
	assert.Equal(t, `(?:^a)|(?:^b)|(?:^exact\.value$)`, pattern("either"))
	assert.Equal(t, "", pattern("open"), "a plain string branch matches anything")
	assert.Equal(t, "^[a-z]+$", pattern("viaDef"))
	assert.Equal(t, uint64(5), *ps.OpenAPI.Properties["viaDef"].Value.MaxLength)
	assert.Equal(t, "^[0-9]+$", ps.OpenAPI.Properties["items"].Value.Items.Value.Pattern)
	assert.Equal(t, "^[a-z]+$", uiParam(t, ps.UI, "viaDef").Validate.Pattern)
}

func TestGenerateErrorSectionOptionsFrom(t *testing.T) {
	ps := generate(t, `parameter: {
	// +usage=Service name
	// +ui:error=Lowercase letters and dashes only
	name: string & =~"^[a-z-]+$"
	// +ui:section=Networking
	port: *80 | int
	// +ui:section=Networking
	// +ui:optionsFrom=configs:image-registry
	registry?: string
	// +ui:expression=never
	literal?: string
}`)
	name := uiParam(t, ps.UI, "name")
	assert.Equal(t, "Lowercase letters and dashes only", name.Validate.Message)
	assert.Equal(t, "^[a-z-]+$", name.Validate.Pattern)
	assert.Equal(t, "Networking", uiParam(t, ps.UI, "port").Style.Section)
	registry := uiParam(t, ps.UI, "registry")
	assert.Equal(t, &uischema.Style{Section: "Networking", OptionsFrom: "configs:image-registry"}, registry.Style)
	assert.Equal(t, "never", uiParam(t, ps.UI, "literal").Style.Expression)
}

func TestGenerateRequiresAddon(t *testing.T) {
	ps := generate(t, `parameter: {
	// +usage=Scale on queue length
	// +ui:requiresAddon=keda
	queueScaling?: bool
	// +ui:requiresAddon= external-secrets
	// +ui:section=Secrets
	secretSource?: *"secret" | "external"
	plain?: string
}`)
	assert.Equal(t, &uischema.Style{RequiresAddon: "keda"}, uiParam(t, ps.UI, "queueScaling").Style)
	assert.Equal(t, "Scale on queue length", uiParam(t, ps.UI, "queueScaling").Description)
	assert.Equal(t, &uischema.Style{Section: "Secrets", RequiresAddon: "external-secrets"}, uiParam(t, ps.UI, "secretSource").Style)
	assert.Nil(t, uiParam(t, ps.UI, "plain").Style)
	ext := ps.OpenAPI.Properties["queueScaling"].Value.Extensions[ExtensionUI]
	assert.Equal(t, UIHints{RequiresAddon: "keda"}, ext)
}

func TestGenerateRequiresAddonForOneChoice(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:requiresAddon=external-secret:external-secrets
	secretSource: *"config" | "external-secret"
	// +ui:requiresAddon=gateway:envoy-gateway
	// +ui:requiresAddon=ingress:ingress-nginx
	expose: *"node-port" | "ingress" | "gateway"
	// +ui:requiresAddon=keda
	// +ui:requiresAddon=true:prometheus
	scaling: *false | bool
}`)
	assert.Equal(t, &uischema.Style{OptionsRequireAddon: map[string]string{"external-secret": "external-secrets"}},
		uiParam(t, ps.UI, "secretSource").Style, "the choice is held back, not the field")
	assert.Equal(t, &uischema.Style{OptionsRequireAddon: map[string]string{"gateway": "envoy-gateway", "ingress": "ingress-nginx"}},
		uiParam(t, ps.UI, "expose").Style, "one line per choice")
	assert.Equal(t, &uischema.Style{RequiresAddon: "keda", OptionsRequireAddon: map[string]string{"true": "prometheus"}},
		uiParam(t, ps.UI, "scaling").Style, "both forms on one field")
	ext := ps.OpenAPI.Properties["secretSource"].Value.Extensions[ExtensionUI]
	assert.Equal(t, UIHints{OptionsRequireAddon: map[string]string{"external-secret": "external-secrets"}}, ext)
}

func TestGenerateOptionLabels(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:optionLabel=initialOnlyNoReset:Set once, never reset
	// +ui:optionLabel=always:Reset on every upgrade
	adminPasswordMode: *"initialOnlyNoReset" | "always"
	// +ui:optionLabel=node-port:Node port: open on every node
	expose: *"node-port" | "ingress"
}`)
	assert.Equal(t, &uischema.Style{OptionLabels: map[string]string{"initialOnlyNoReset": "Set once, never reset", "always": "Reset on every upgrade"}},
		uiParam(t, ps.UI, "adminPasswordMode").Style, "one line per choice")
	assert.Equal(t, &uischema.Style{OptionLabels: map[string]string{"node-port": "Node port: open on every node"}},
		uiParam(t, ps.UI, "expose").Style, "the first colon ends the value, so a label may have one")
	ext := ps.OpenAPI.Properties["expose"].Value.Extensions[ExtensionUI]
	assert.Equal(t, UIHints{OptionLabels: map[string]string{"node-port": "Node port: open on every node"}}, ext)
}

func TestGenerateSourceSchemas(t *testing.T) {
	ss, err := GenerateSourceSchemas(context.Background(), `
import "vela/kube"

#Endpoint: {
	host: string
	port: int & >0 & <65536
}

parameter: {
	// +usage=Secret the database details are read from
	secret: string
	kind: *"postgres" | "mysql"
	if kind == "mysql" {
		// +usage=Character set of the connection
		charset: *"utf8mb4" | string
	}
}

// Every field is read by $(source.<name>.<field>).
schema: {
	// +usage=Where the database listens
	endpoint: #Endpoint
	replicas?: [...#Endpoint]
	tls: bool
}

secret: kube.#Read & {$params: resource: {apiVersion: "v1", kind: "Secret", metadata: name: parameter.secret}}
output: endpoint: host: secret.$returns.value.data.host
`)
	require.NoError(t, err)

	assert.Equal(t, []string{"secret"}, sortedRequired(ss.Parameter.OpenAPI.Required))
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "mysql"}}, uiParam(t, ss.Parameter.UI, "charset").Conditions)

	out := ss.Output
	require.NotNil(t, out)
	assert.Equal(t, []string{"endpoint", "tls"}, sortedRequired(out.Required))
	endpoint := out.Properties["endpoint"].Value
	assert.Equal(t, "Where the database listens", endpoint.Description)
	assert.True(t, endpoint.Properties["port"].Value.Type.Is("integer"))
	assert.True(t, out.Properties["replicas"].Value.Items.Value.Properties["host"].Value.Type.Is("string"))
}

func TestGenerateSourceSchemasWithoutSchema(t *testing.T) {
	ss, err := GenerateSourceSchemas(context.Background(), `parameter: name: string
output: name: parameter.name`)
	require.NoError(t, err)
	assert.Nil(t, ss.Output, "a source without a schema declares no output shape")
	assert.NotNil(t, ss.Parameter.OpenAPI.Properties["name"])
}

func sortedRequired(r []string) []string {
	out := append([]string(nil), r...)
	sort.Strings(out)
	return out
}

func TestGenerateParameterSchemasAtReadsContext(t *testing.T) {
	ps, err := GenerateParameterSchemasAt(context.Background(), `template: parameter: ns: *context.namespace | string`, "template")
	require.NoError(t, err)
	assert.True(t, ps.OpenAPI.Properties["ns"].Value.Type.Is("string"))

	_, err = GenerateParameterSchemasAt(context.Background(), `template: parameter: ns: string`, "tempalte")
	assert.Error(t, err, "a path that does not resolve is an error")
}

func TestGenerateListOfObjectUnion(t *testing.T) {
	ps := generate(t, `parameter: mounts: [...({pvc: string} | {configMap: string})]`)
	p := uiParam(t, ps.UI, "mounts")
	assert.Equal(t, "Structs", p.UIType)
	assert.Len(t, p.SubParameters, 2)
}

func TestGenerateObjectUnion(t *testing.T) {
	ps := generate(t, `parameter: target: {host: string, port: int} | {socket: string, port: int}`)
	target := uiParam(t, ps.UI, "target")
	assert.False(t, uiParam(t, target.SubParameters, "host").Validate.Required, "only one variant has host")
	assert.False(t, uiParam(t, target.SubParameters, "socket").Validate.Required, "only one variant has socket")
	assert.True(t, uiParam(t, target.SubParameters, "port").Validate.Required, "every variant requires port")
	schema := ps.OpenAPI.Properties["target"].Value
	require.Len(t, schema.OneOf, 2)
	assert.Equal(t, []string{"host", "port"}, schema.OneOf[0].Value.Required)
}

func TestGenerateObjectUnionSharedName(t *testing.T) {
	ps := generate(t, `parameter: {
	value: {value: string} | {value: int}
	port: {port?: string} | {port: int}
}`)
	v := ps.OpenAPI.Properties["value"].Value.Properties["value"].Value
	require.Len(t, v.OneOf, 2, "value is a string or an integer")
	assert.True(t, v.OneOf[0].Value.Type.Is("string"))
	assert.True(t, v.OneOf[1].Value.Type.Is("integer"))
	sub := uiParam(t, ps.UI, "value").SubParameters
	require.Len(t, sub, 1, "one form field for value")
	assert.Equal(t, "Input", sub[0].UIType)
	assert.True(t, sub[0].Validate.Required, "every variant requires value")
	assert.False(t, uiParam(t, uiParam(t, ps.UI, "port").SubParameters, "port").Validate.Required)
}

func TestGenerateRequiresOnlyUnderFullConjunction(t *testing.T) {
	ps := generate(t, `parameter: {type: "a" | "b", if type == "a" {mode: "on" | "off", if mode == "on" {y: string}}}`)
	require.Len(t, ps.OpenAPI.OneOf, 2)
	assert.Equal(t, []string{"mode"}, ps.OpenAPI.OneOf[0].Value.Required, "y is required only when mode is on as well")
}

func TestGenerateGenerateHint(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:generate=bcrypt
	// +ui:type=Password
	passwordHash?: string
	// +ui:generate=hex32
	signingKey?: string
	// +ui:generate=uuid
	unknown?: string
}`)
	hash := uiParam(t, ps.UI, "passwordHash")
	assert.Equal(t, "Password", hash.UIType)
	assert.Equal(t, &uischema.Style{Generate: "bcrypt"}, hash.Style)
	assert.Equal(t, &uischema.Style{Generate: "hex32"}, uiParam(t, ps.UI, "signingKey").Style)
	ext := ps.OpenAPI.Properties["signingKey"].Value.Extensions[ExtensionUI]
	assert.Equal(t, UIHints{Generate: "hex32"}, ext)
	assert.Nil(t, uiParam(t, ps.UI, "unknown").Style, "only what VelaUX can make is kept")
}

func TestGenerateDocsHint(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:docs=https://docs.kargo.io/operator-guide/basics
	// +ui:label=Admin Account
	adminAccount: *true | bool
	// +ui:docs=javascript:alert(1)
	unsafe?: string
	// +ui:docs=https://
	noHost?: string
}`)
	assert.Equal(t, &uischema.Style{Docs: "https://docs.kargo.io/operator-guide/basics"}, uiParam(t, ps.UI, "adminAccount").Style)
	assert.Nil(t, uiParam(t, ps.UI, "unsafe").Style, "only an http or https link is kept")
	assert.Nil(t, uiParam(t, ps.UI, "noHost").Style, "a link names a host")
	ext := ps.OpenAPI.Properties["adminAccount"].Value.Extensions[ExtensionUI]
	assert.Equal(t, UIHints{Label: "Admin Account", Docs: "https://docs.kargo.io/operator-guide/basics"}, ext)
}

func TestGenerateStructWithMoreNames(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:type=SwitchMap
	featureGates?: {
		// +ui:label=CEL Omit Function
		CELOmitFunction?: bool
		DeletionPolicy?:  bool
		[string]: bool
	}
	plain?: {name?: string}
}`)
	gates := uiParam(t, ps.UI, "featureGates")
	assert.Equal(t, "SwitchMap", gates.UIType)
	require.Len(t, gates.SubParameters, 2)
	assert.Equal(t, "CEL Omit Function", gates.SubParameters[0].Label)
	require.NotNil(t, gates.Additional, "a name the struct does not list can be set too")
	assert.True(t, *gates.Additional)
	assert.Equal(t, "Switch", gates.AdditionalParameter.UIType)
	plain := uiParam(t, ps.UI, "plain")
	assert.Nil(t, plain.Additional)
	assert.Nil(t, plain.AdditionalParameter)
}

func TestGenerateOneOf(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:oneOf
	promotion?: {
		// +ui:label=GitOps
		gitops: {repoURL: string, branch: *"main" | string}
		note?: string
	} | {
		steps: [...{uses: string}]
		note?: string
	} | {
		// +ui:advanced
		// +ui:label=Argo CD Task
		task: {name: string}
	}
	// +ui:oneOf
	subscriptions: [...{
		git: {repoURL: string}
	} | {
		image: {repoURL: string}
	}]
	plain?: {a: string} | {b: string}
}`)
	promotion := uiParam(t, ps.UI, "promotion")
	assert.Equal(t, "Group", promotion.UIType)
	assert.Equal(t, []uischema.GroupOption{
		{Label: "GitOps", Keys: []string{"gitops", "note"}},
		{Label: "Steps", Keys: []string{"steps", "note"}},
		{Label: "Argo CD Task", Keys: []string{"task"}, Advanced: true},
	}, promotion.SubParameterGroupOption)
	task := uiParam(t, promotion.SubParameters, "task")
	assert.Nil(t, task.Style, "the branch's advanced marks the option, not the field inside it")

	subs := uiParam(t, ps.UI, "subscriptions")
	assert.Equal(t, "Structs", subs.UIType)
	assert.Equal(t, []uischema.GroupOption{
		{Label: "Git", Keys: []string{"git"}},
		{Label: "Image", Keys: []string{"image"}},
	}, subs.SubParameterGroupOption)

	assert.Nil(t, uiParam(t, ps.UI, "plain").SubParameterGroupOption, "a choice without the hint keeps the union alone")
	ext := ps.OpenAPI.Properties["promotion"].Value.Extensions[ExtensionUI]
	assert.Equal(t, UIHints{OneOf: true}, ext)
}

func TestGenerateShowWhenChecked(t *testing.T) {
	ps := generate(t, `parameter: {
	mode: *"a" | "b"
	tls?: {
		enabled: *false | bool
		// +ui:showWhen=enabled
		cert?: string
		// +ui:showWhen=../mode == "a"
		up?: string
		// +ui:showWhen=../nosuch
		upTypo?: string
	}
	// +ui:showWhen=tls.enabled
	child?: string
	// +ui:showWhen=tls.nosuch
	childTypo?: string
	// +ui:showWhen=nosuch == 1
	typo?: string
	// +ui:showWhen=mode == "a"
	// +ui:showWhen=nosuch
	oneTypo?: string
	// +ui:showWhen=mode > 1
	outside?: string
	// +ui:showWhen=mode == "b"
	needed: string
	items?: [...{
		// +ui:showWhen=../mode == "b"
		x?: string
	}]
}`)
	ext := func(name string) any {
		t.Helper()
		return ps.OpenAPI.Properties[name].Value.Extensions[ExtensionUI]
	}
	tls := uiParam(t, ps.UI, "tls")
	assert.Equal(t, []uischema.Condition{{JSONKey: "enabled", Value: true}}, uiParam(t, tls.SubParameters, "cert").Conditions)
	assert.Equal(t, []uischema.Condition{{JSONKey: "../mode", Value: "a"}}, uiParam(t, tls.SubParameters, "up").Conditions)
	assert.Empty(t, uiParam(t, tls.SubParameters, "upTypo").Conditions, "../ names a field the enclosing form lacks")
	assert.Nil(t, ps.OpenAPI.Properties["tls"].Value.Properties["upTypo"].Value.Extensions[ExtensionUI], "nested x-vela-ui drops it too")
	assert.Equal(t, []uischema.Condition{{JSONKey: "tls.enabled", Value: true}}, uiParam(t, ps.UI, "child").Conditions)
	for _, name := range []string{"childTypo", "typo", "outside"} {
		assert.Empty(t, uiParam(t, ps.UI, name).Conditions, name)
		assert.Nil(t, ext(name), "%s: x-vela-ui keeps only the conditions the form gets", name)
	}
	assert.Equal(t, []uischema.Condition{{JSONKey: "mode", Value: "a"}}, uiParam(t, ps.UI, "oneTypo").Conditions)
	assert.Equal(t, UIHints{ShowWhen: []string{`mode == "a"`}}, ext("oneTypo"), "the other lines stand")

	needed := uiParam(t, ps.UI, "needed")
	assert.True(t, needed.Validate.Required)
	assert.Empty(t, needed.Conditions, "a required field is never hidden")
	assert.Nil(t, ext("needed"))

	items := uiParam(t, ps.UI, "items")
	assert.Equal(t, []uischema.Condition{{JSONKey: "../mode", Value: "b"}}, uiParam(t, items.SubParameters, "x").Conditions,
		"../ in a row reads the form holding the list")
}

func TestGenerateChoiceHintsChecked(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:optionLabel=agro:Argo CD
	// +ui:optionLabel=argo:Argo CD
	installWith: *"vela" | "flux" | "argo"
	// +ui:requiresAddon=:fluxcd
	// +ui:requiresAddon=flux:fluxcd
	other: *"vela" | "flux"
	// +ui:requiresAddon=true:prometheus
	// +ui:requiresAddon=yes:prometheus
	scaling: *false | bool
	// +ui:optionLabel=x:X
	// +ui:requiresAddon=x:keda
	free?: string
	// +ui:optionLabel=:Default
	medium: *"" | "Memory"
	// +ui:optionsFrom=configs:registry
	// +ui:optionLabel=hub:Docker Hub
	// +ui:requiresAddon=ghcr:github
	registry?: string
}`)
	assert.Equal(t, map[string]string{"argo": "Argo CD"}, uiParam(t, ps.UI, "installWith").Style.OptionLabels, "a choice the field lacks is dropped")
	assert.Equal(t, UIHints{OptionLabels: map[string]string{"argo": "Argo CD"}}, ps.OpenAPI.Properties["installWith"].Value.Extensions[ExtensionUI], "x-vela-ui drops it too")
	assert.Equal(t, map[string]string{"flux": "fluxcd"}, uiParam(t, ps.UI, "other").Style.OptionsRequireAddon)
	assert.Equal(t, map[string]string{"true": "prometheus"}, uiParam(t, ps.UI, "scaling").Style.OptionsRequireAddon, "a bool's choices are true and false")
	assert.Nil(t, uiParam(t, ps.UI, "free").Style, "a field with no choices takes no per-choice hint")
	assert.Nil(t, ps.OpenAPI.Properties["free"].Value.Extensions[ExtensionUI])
	assert.Equal(t, map[string]string{"": "Default"}, uiParam(t, ps.UI, "medium").Style.OptionLabels, "the empty choice is a real one")
	registry := uiParam(t, ps.UI, "registry").Style
	assert.Equal(t, map[string]string{"hub": "Docker Hub"}, registry.OptionLabels, "optionsFrom choices are read when the form opens, so none is dropped")
	assert.Equal(t, map[string]string{"ghcr": "github"}, registry.OptionsRequireAddon)
	assert.Equal(t, UIHints{
		OptionsFrom:         "configs:registry",
		OptionLabels:        map[string]string{"hub": "Docker Hub"},
		OptionsRequireAddon: map[string]string{"ghcr": "github"},
	}, ps.OpenAPI.Properties["registry"].Value.Extensions[ExtensionUI], "x-vela-ui keeps them too")
}

func TestGenerateOneOfSameKeys(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:oneOf
	v?: {x: string} | {x: int}
}`)
	assert.Nil(t, uiParam(t, ps.UI, "v").SubParameterGroupOption, "branches with the same fields are no choice between forms")
}

func TestGenerateOneOfRepeatedBranch(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ui:oneOf
	v?: {x: string} | {x: int} | {y: string}
	// +ui:oneOf
	w?: {"a\u0000b": string} | {a: string, b: string}
}`)
	var labels []string
	for _, o := range uiParam(t, ps.UI, "v").SubParameterGroupOption {
		labels = append(labels, o.Label)
	}
	assert.Equal(t, []string{"X", "Y"}, labels, "a repeated branch is one option, and the others stand")
	assert.Len(t, uiParam(t, ps.UI, "w").SubParameterGroupOption, 2, "field names are compared whole, whatever they hold")
}
