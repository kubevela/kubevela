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
	"testing"

	"github.com/stretchr/testify/assert"

	uischema "github.com/oam-dev/kubevela/pkg/utils/schema"
)

func TestGenerateIgnoredParameter(t *testing.T) {
	ps := generate(t, `parameter: {
	// +ignore
	internal: string
	// +ignore
	// +usage=Shown in the form
	described: string
}`)
	assert.Equal(t, "", uiParam(t, ps.UI, "internal").Description, "+ignore is CLI metadata, not prose")
	assert.Equal(t, "Shown in the form", uiParam(t, ps.UI, "described").Description)
	assert.Equal(t, "keep +ignore here", parseDoc("keep +ignore here").description)
}

func TestParseShowWhen(t *testing.T) {
	cases := []struct {
		expr string
		want uischema.Condition
		ok   bool
	}{
		{`installWith == "vela"`, uischema.Condition{JSONKey: "installWith", Value: "vela"}, true},
		{`installWith=="vela"`, uischema.Condition{JSONKey: "installWith", Value: "vela"}, true},
		{`certificates != "own-secrets"`, uischema.Condition{JSONKey: "certificates", Op: "!=", Value: "own-secrets"}, true},
		{`replicas == 2`, uischema.Condition{JSONKey: "replicas", Value: float64(2)}, true},
		{`expose in ["ingress", "gateway"]`, uischema.Condition{JSONKey: "expose", Op: "in", Value: []any{"ingress", "gateway"}}, true},
		{`pullRequest`, uischema.Condition{JSONKey: "pullRequest", Value: true}, true},
		{`!pullRequest`, uischema.Condition{JSONKey: "pullRequest", Op: "!=", Value: true}, true},
		{`tls.enabled`, uischema.Condition{JSONKey: "tls.enabled", Value: true}, true},
		{`../mode == "push"`, uischema.Condition{JSONKey: "../mode", Value: "push"}, true},
		{`name != "a==b"`, uischema.Condition{JSONKey: "name", Op: "!=", Value: "a==b"}, true},
		{`installWith == vela`, uischema.Condition{}, false},
		{`expose in "ingress"`, uischema.Condition{}, false},
		{`a > 2`, uischema.Condition{}, false},
		{`a && b`, uischema.Condition{}, false},
		{``, uischema.Condition{}, false},
	}
	for _, c := range cases {
		got, ok := parseShowWhen(c.expr)
		assert.Equal(t, c.ok, ok, c.expr)
		if c.ok {
			assert.Equal(t, c.want, got, c.expr)
		}
	}
}

func TestGenerateShowWhen(t *testing.T) {
	ps := generate(t, `parameter: {
	installWith: *"vela" | "flux" | "argo"
	// +ui:showWhen=installWith == "vela"
	releaseName?: string
	pullRequest: *false | bool
	// +ui:showWhen=pullRequest
	// +ui:showWhen=installWith in ["vela", "flux"]
	pullRequestProvider?: "github" | "gitlab"
	certificates: *"built-in" | "cert-manager"
	if certificates == "cert-manager" {
		// +ui:showWhen=!pullRequest
		issuer?: string
	}
	// +ui:showWhen=installWith > 1
	unchecked?: string
}`)
	assert.Equal(t, []uischema.Condition{{JSONKey: "installWith", Value: "vela"}}, uiParam(t, ps.UI, "releaseName").Conditions)
	assert.Equal(t, []uischema.Condition{
		{JSONKey: "pullRequest", Value: true},
		{JSONKey: "installWith", Op: "in", Value: []any{"vela", "flux"}},
	}, uiParam(t, ps.UI, "pullRequestProvider").Conditions, "every line must hold")
	assert.Equal(t, []uischema.Condition{
		{JSONKey: "certificates", Value: "cert-manager"},
		{JSONKey: "pullRequest", Op: "!=", Value: true},
	}, uiParam(t, ps.UI, "issuer").Conditions, "added to the conditions the CUE gives")
	assert.Empty(t, uiParam(t, ps.UI, "unchecked").Conditions, "an expression outside the grammar shows the field")
	ext := ps.OpenAPI.Properties["releaseName"].Value.Extensions[ExtensionUI]
	assert.Equal(t, UIHints{ShowWhen: []string{`installWith == "vela"`}}, ext)
}
