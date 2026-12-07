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

package process

import (
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/stretchr/testify/assert"

	"github.com/kubevela/workflow/pkg/cue/model"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	"github.com/kubevela/workflow/pkg/cue/process"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
)

func TestContext(t *testing.T) {
	baseTemplate := `
image: "myserver"
`

	inst := cuecontext.New().CompileString(baseTemplate)
	base, err := model.NewBase(inst)
	if err != nil {
		t.Error(err)
		return
	}

	serviceTemplate := `
	apiVersion: "v1"
    kind:       "ConfigMap"
`

	svcInst := cuecontext.New().CompileString(serviceTemplate)

	svcIns, err := model.NewOther(svcInst)
	if err != nil {
		t.Error(err)
		return
	}

	svcAux := process.Auxiliary{
		Ins:  svcIns,
		Name: "service",
	}

	svcAuxWithAbnormalName := process.Auxiliary{
		Ins:  svcIns,
		Name: "service-1",
	}

	targetParams := map[string]interface{}{
		"parameter1": "string",
		"parameter2": map[string]string{
			"key1": "value1",
			"key2": "value2",
		},
		"parameter3": []string{"item1", "item2"},
	}
	targetData := map[string]interface{}{
		"int":    10,
		"string": "mytxt",
		"bool":   false,
		"map": map[string]interface{}{
			"key": "value",
		},
		"slice": []string{
			"str1", "str2", "str3",
		},
	}
	targetArbitraryData := map[string]interface{}{
		"int":    10,
		"string": "mytxt",
		"bool":   false,
		"map": map[string]interface{}{
			"key": "value",
		},
		"slice": []string{
			"str1", "str2", "str3",
		},
	}

	ctx := NewContext(ContextData{
		AppName:         "myapp",
		CompName:        "mycomp",
		Namespace:       "myns",
		AppRevisionName: "myapp-v1",
		WorkflowName:    "myworkflow",
		PublishVersion:  "mypublishversion",
	})
	ctx.SetBase(base)
	ctx.AppendAuxiliaries(svcAux)
	ctx.AppendAuxiliaries(svcAuxWithAbnormalName)
	ctx.SetParameters(targetParams)
	ctx.PushData(ContextDataArtifacts, targetData)
	ctx.PushData("arbitraryData", targetArbitraryData)

	c, err := ctx.BaseContextFile()
	if err != nil {
		t.Error(err)
		return
	}
	ctxInst := cuecontext.New().CompileString(c)

	gName, err := ctxInst.LookupPath(value.FieldPath("context", ContextName)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, "mycomp", gName)

	myAppName, err := ctxInst.LookupPath(value.FieldPath("context", ContextAppName)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, "myapp", myAppName)

	myAppRevision, err := ctxInst.LookupPath(value.FieldPath("context", ContextAppRevision)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, "myapp-v1", myAppRevision)

	myAppRevisionNum, err := ctxInst.LookupPath(value.FieldPath("context", ContextAppRevisionNum)).Int64()
	assert.Equal(t, nil, err)
	assert.Equal(t, int64(1), myAppRevisionNum)

	myWorkflowName, err := ctxInst.LookupPath(value.FieldPath("context", ContextWorkflowName)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, "myworkflow", myWorkflowName)

	myPublishVersion, err := ctxInst.LookupPath(value.FieldPath("context", ContextPublishVersion)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, "mypublishversion", myPublishVersion)

	inputJs, err := ctxInst.LookupPath(value.FieldPath("context", OutputFieldName)).MarshalJSON()
	assert.Equal(t, nil, err)
	assert.Equal(t, `{"image":"myserver"}`, string(inputJs))

	outputsJs, err := ctxInst.LookupPath(value.FieldPath("context", OutputsFieldName, "service")).MarshalJSON()
	assert.Equal(t, nil, err)
	assert.Equal(t, "{\"apiVersion\":\"v1\",\"kind\":\"ConfigMap\"}", string(outputsJs))

	outputsJs, err = ctxInst.LookupPath(value.FieldPath("context", OutputsFieldName, "service-1")).MarshalJSON()
	assert.Equal(t, nil, err)
	assert.Equal(t, "{\"apiVersion\":\"v1\",\"kind\":\"ConfigMap\"}", string(outputsJs))

	ns, err := ctxInst.LookupPath(value.FieldPath("context", ContextNamespace)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, "myns", ns)

	params, err := ctxInst.LookupPath(value.FieldPath("context", ParameterFieldName)).MarshalJSON()
	assert.Equal(t, nil, err)
	assert.Equal(t, "{\"parameter1\":\"string\",\"parameter2\":{\"key1\":\"value1\",\"key2\":\"value2\"},\"parameter3\":[\"item1\",\"item2\"]}", string(params))

	artifacts, err := ctxInst.LookupPath(value.FieldPath("context", ContextDataArtifacts)).MarshalJSON()
	assert.Equal(t, nil, err)
	assert.Equal(t, "{\"bool\":false,\"int\":10,\"map\":{\"key\":\"value\"},\"slice\":[\"str1\",\"str2\",\"str3\"],\"string\":\"mytxt\"}", string(artifacts))

	arbitraryData, err := ctxInst.LookupPath(value.FieldPath("context", "arbitraryData")).MarshalJSON()
	assert.Equal(t, nil, err)
	assert.Equal(t, "{\"bool\":false,\"int\":10,\"map\":{\"key\":\"value\"},\"slice\":[\"str1\",\"str2\",\"str3\"],\"string\":\"mytxt\"}", string(arbitraryData))
}

func TestParseClusterVersion(t *testing.T) {
	types.ControlPlaneClusterVersion = types.ClusterVersion{Minor: "18+"}
	got := parseClusterVersion(types.ClusterVersion{})
	assert.Equal(t, got["minor"], int64(18))

	types.ControlPlaneClusterVersion = types.ClusterVersion{Minor: "22-"}
	got = parseClusterVersion(types.ClusterVersion{})
	assert.Equal(t, got["minor"], int64(22))
}

func TestPolicyVersionContextFields(t *testing.T) {
	policyName := "my-policy"
	policyType := "my-policy-type"
	policyRevisionName := "my-policy-v3"
	policyRevision := int64(3)
	policyRevisionHash := "abc123def456"

	ctx := NewContext(ContextData{
		AppName:         "myapp",
		CompName:        "mycomp",
		Namespace:       "myns",
		AppRevisionName: "myapp-v1",
	})
	ctx.PushData(ContextPolicyName, policyName)
	ctx.PushData(ContextPolicyType, policyType)
	ctx.PushData(ContextPolicyRevisionName, policyRevisionName)
	ctx.PushData(ContextPolicyRevision, policyRevision)
	ctx.PushData(ContextPolicyRevisionHash, policyRevisionHash)

	c, err := ctx.BaseContextFile()
	if err != nil {
		t.Error(err)
		return
	}

	ctxInst := cuecontext.New().CompileString(c)

	// Verify policyName
	gotPolicyName, err := ctxInst.LookupPath(value.FieldPath("context", ContextPolicyName)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, policyName, gotPolicyName)

	// Verify policyType
	gotPolicyType, err := ctxInst.LookupPath(value.FieldPath("context", ContextPolicyType)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, policyType, gotPolicyType)

	// Verify policyRevisionName
	gotRevisionName, err := ctxInst.LookupPath(value.FieldPath("context", ContextPolicyRevisionName)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, policyRevisionName, gotRevisionName)

	// Verify policyRevision
	gotRevision, err := ctxInst.LookupPath(value.FieldPath("context", ContextPolicyRevision)).Int64()
	assert.Equal(t, nil, err)
	assert.Equal(t, policyRevision, gotRevision)

	// Verify policyRevisionHash
	gotHash, err := ctxInst.LookupPath(value.FieldPath("context", ContextPolicyRevisionHash)).String()
	assert.Equal(t, nil, err)
	assert.Equal(t, policyRevisionHash, gotHash)
}

func TestNewContextNilLabelsAndAnnotations(t *testing.T) {
	// When AppLabels/AppAnnotations are nil (e.g. app has no labels),
	// context.appLabels and context.appAnnotations must be empty structs,
	// not null — so CUE field access like context.appLabels["key"] does not error.
	ctx := NewContext(ContextData{
		AppName:  "myapp",
		CompName: "mycomp",
		// AppLabels and AppAnnotations intentionally omitted (nil)
	})

	c, err := ctx.BaseContextFile()
	assert.NoError(t, err)

	v := cuecontext.New().CompileString(c)

	labels := v.LookupPath(value.FieldPath("context", ContextAppLabels))
	assert.True(t, labels.Exists(), "context.appLabels should exist")
	assert.NoError(t, labels.Err(), "context.appLabels should not be an error value")

	annotations := v.LookupPath(value.FieldPath("context", ContextAppAnnotations))
	assert.True(t, annotations.Exists(), "context.appAnnotations should exist")
	assert.NoError(t, annotations.Err(), "context.appAnnotations should not be an error value")
}

func TestNewContextAppNamespace(t *testing.T) {
	read := func(data ContextData) string {
		c, err := NewContext(data).BaseContextFile()
		assert.NoError(t, err)
		v := cuecontext.New().CompileString(c)
		s, err := v.LookupPath(value.FieldPath("context", ContextAppNamespace)).String()
		assert.NoError(t, err)
		return s
	}
	// A topology policy moves the component; context.namespace follows it, appNamespace does not.
	assert.Equal(t, "team-a", read(ContextData{AppName: "shop", CompName: "redis", Namespace: "team-a-prod", AppNamespace: "team-a"}))
	assert.Equal(t, "team-a", read(ContextData{AppName: "shop", CompName: "redis", Namespace: "team-a"}))
}

func TestUsesContextComponents(t *testing.T) {
	cases := map[string]struct {
		templates []string
		want      bool
	}{
		"empty":                          {templates: []string{""}, want: false},
		"other context fields":           {templates: []string{`output: {name: context.name, app: context.appName, image: context.output.spec.image}`}, want: false},
		"index other context key":        {templates: []string{`output: name: context["appName"]`}, want: false},
		"context field decl only":        {templates: []string{"context: _\noutput: kind: \"ConfigMap\""}, want: false},
		"shadowed selector":              {templates: []string{`output: x: foo.context.components`}, want: false},
		"comment and string":             {templates: []string{"// context.components\noutput: note: \"context.components\""}, want: false},
		"let shadows context":            {templates: []string{"let context = {components: 1}\noutput: x: context.components"}, want: false},
		"for shadows context":            {templates: []string{"output: [for context in [{components: 1}] {context.components}]"}, want: false},
		"for key shadows context":        {templates: []string{"output: [for context, v in [{a: 1}] {context.components}]"}, want: false},
		"for source still reads":         {templates: []string{"output: [for context in context.components {context}]"}, want: true},
		"package context":                {templates: []string{"package context\noutput: kind: \"ConfigMap\""}, want: false},
		"import context alias":           {templates: []string{"import context \"strings\"\noutput: x: context.components"}, want: false},
		"context components constraint":  {templates: []string{"context: components: [_, ...]\noutput: kind: \"ConfigMap\""}, want: true},
		"context pattern constraint":     {templates: []string{"context: {name: string, [string]: string}\noutput: kind: \"ConfigMap\""}, want: true},
		"context definition constraint":  {templates: []string{"#Context: components: [_, ...]\ncontext: #Context\noutput: kind: \"ConfigMap\""}, want: true},
		"context embed constraint":       {templates: []string{"#Context: components: [_, ...]\ncontext: {#Context}\noutput: kind: \"ConfigMap\""}, want: true},
		"top-level embed conservative":   {templates: []string{"#Base: context: components: [_, ...]\n#Base\noutput: kind: \"ConfigMap\""}, want: true},
		"context other field constraint": {templates: []string{"context: {name: string, ...}\noutput: kind: \"ConfigMap\""}, want: false},
		"top-level context decl":         {templates: []string{"context: _\noutput: items: context.components"}, want: true},
		"direct selector":                {templates: []string{`output: items: context.components`}, want: true},
		"string selector":                {templates: []string{`output: items: context."components"`}, want: true},
		"string index":                   {templates: []string{`output: items: context["components"]`}, want: true},
		"interpolation":                  {templates: []string{`output: msg: "\(len(context.components))"`}, want: true},
		"dynamic index":                  {templates: []string{"parameter: k: string\noutput: v: context[parameter.k]"}, want: true},
		"alias clause":                   {templates: []string{"c=context\noutput: items: c.components"}, want: true},
		"wholesale alias":                {templates: []string{"_c: context\noutput: items: _c.components"}, want: true},
		"wholesale arg":                  {templates: []string{`output: raw: context`}, want: true},
		"ancestor uses components":       {templates: []string{`output: name: context.name`, `extra: context.components`}, want: true},
		"parse error conservative":       {templates: []string{`output: {{{`}, want: true},
		"excessive nesting conservative": {
			templates: []string{strings.Repeat("{", nesting.MaxDepth+1) + strings.Repeat("}", nesting.MaxDepth+1)},
			want:      true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, UsesContextComponents(tc.templates...))
		})
	}
}

func TestBaseContextFileFor(t *testing.T) {
	ctx := NewContext(ContextData{
		AppName:    "app",
		CompName:   "web",
		Namespace:  "default",
		Components: []common.ApplicationComponent{{Name: "crd-comp", Type: "k8s-objects"}},
	})

	without, err := BaseContextFileFor(ctx, `output: name: context.name`)
	assert.NoError(t, err)
	vWithout := cuecontext.New().CompileString(without)
	assert.NoError(t, vWithout.Err())
	assert.False(t, vWithout.LookupPath(value.FieldPath("context", ContextComponents)).Exists())
	assert.NotNil(t, ctx.GetData(ContextComponents), "GetData must preserve Components after BaseContextFileFor")

	with, err := BaseContextFileFor(ctx, `output: comps: context.components`)
	assert.NoError(t, err)
	vWith := cuecontext.New().CompileString(with)
	assert.NoError(t, vWith.Err())
	assert.True(t, vWith.LookupPath(value.FieldPath("context", ContextComponents)).Exists())
	compName, err := vWith.LookupPath(cue.ParsePath("context.components[0].name")).String()
	assert.NoError(t, err)
	assert.Equal(t, "crd-comp", compName)
}
