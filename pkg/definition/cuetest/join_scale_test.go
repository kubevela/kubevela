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

package cuetest

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"github.com/stretchr/testify/require"
)

// Beyond the volume and host alias dedupes, three shipped definitions matched each entry of a
// tenant-controlled list against every entry of another: deploy-components checked
// each requested component with list.Contains over the loaded names and scanned the requested
// components for each loaded one, vela-component kept the first trait of each type by scanning
// all traits for each trait, and vela-app scanned every placement for each component name. These
// tests render each rewritten definition against the old one, under both CUE evaluators, and
// render each with a large list under a time bound.

// providerStubs stand in for the vela/* provider packages, so the definitions render offline: a
// provider's $returns is filled by the test, as the workflow would fill it. The placements stub
// derives one placement per policy, so the test sees which policies each component was given.
const providerStubs = `
oam: {
	#LoadComponets: {
		$params: app?: string
		$returns: value?: {...}
		...
	}
	#ApplyComponent: {
		$params: {...}
		...
	}
}
multicluster: #GetPlacementsFromTopologyPolicies: {
	$params: policies: [...string]
	$returns: placements: [for p in $params.policies {cluster: p, namespace: "ns-\(p)"}]
	...
}
builtin: #Fail: {
	$params: message: string
	...
}
kube: #Get: {
	$params: {...}
	$returns?: {...}
	...
}
`

// stubbed is a definition file with its vela/* imports replaced by providerStubs.
func stubbed(t *testing.T, file string) string {
	t.Helper()
	f, err := parser.ParseFile(file, nil, parser.ParseComments)
	require.NoError(t, err)
	var decls []ast.Decl
	for _, decl := range f.Decls {
		imp, ok := decl.(*ast.ImportDecl)
		if !ok {
			decls = append(decls, decl)
			continue
		}
		var specs []*ast.ImportSpec
		for _, spec := range imp.Specs {
			path, err := strconv.Unquote(spec.Path.Value)
			require.NoError(t, err)
			if !strings.HasPrefix(path, "vela/") {
				specs = append(specs, spec)
			}
		}
		if len(specs) > 0 {
			imp.Specs = specs
			decls = append(decls, imp)
		}
	}
	f.Decls = decls
	f.Imports = nil
	b, err := format.Node(f)
	require.NoError(t, err)
	return string(b) + providerStubs
}

// observe renders path: its JSON, or a marker when it is absent or does not evaluate. An error
// marker carries the error's text, so two different failures do not compare equal.
func observe(version cuecontext.EvalVersion, src, path string) string {
	v := cuecontext.New(cuecontext.EvaluatorVersion(version)).CompileString(src)
	if err := v.Err(); err != nil {
		return "<compile error: " + err.Error() + ">"
	}
	out := v.LookupPath(cue.ParsePath(path))
	if err := out.Err(); err != nil {
		return "<error: " + err.Error() + ">"
	}
	if !out.Exists() {
		return "<absent>"
	}
	b, err := out.MarshalJSON()
	if err != nil {
		return "<error: " + err.Error() + ">"
	}
	return string(b)
}

// isErrorMarker reports whether observe found an error rather than a value.
func isErrorMarker(s string) bool {
	return strings.HasPrefix(s, "<error") || strings.HasPrefix(s, "<compile error")
}

type joinCase struct {
	definition string // under shippedDefinitions and, as <base>.old.cue, testdata/dedup
	paths      []string
}

func (c joinCase) sources(t *testing.T) (old, shipped string) {
	t.Helper()
	return stubbed(t, filepath.Join("testdata/dedup", filepath.Base(c.definition)+".old.cue")),
		stubbed(t, filepath.Join(shippedDefinitions, c.definition+".cue"))
}

// deployScaleComponents is the number of components TestJoinsScale deploys (see there).
const deployScaleComponents = 10000

var (
	deployComponents = joinCase{"workflowstep/deploy-components", []string{"template.deploy", "template.validateComponents"}}
	velaComponent    = joinCase{"source/vela-component", []string{"template.output", "template.errs"}}
	velaApp          = joinCase{"source/vela-app", []string{"template.output"}}
)

// deployInput fills the loaded components and the step's parameter. loaded nil leaves the
// components unloaded, as before the workflow runs the load.
func deployInput(t *testing.T, loaded []string, requested []map[string]any) string {
	t.Helper()
	out := "\ntemplate: parameter: components: " + toJSON(t, requested) + "\n"
	if loaded != nil {
		value := map[string]any{}
		for _, name := range loaded {
			value[name] = map[string]any{"name": name, "type": "webservice"}
		}
		out += "template: components: $returns: value: " + toJSON(t, value) + "\n"
	}
	return out
}

// randomDeploy picks loaded names and requests drawn from a wider set, so some requests name no
// loaded component, and some name one twice (with the same policies, which unify).
func randomDeploy(r *rand.Rand) ([]string, []map[string]any) {
	names := []string{"web", "db", "cache", "0", "_hidden", "#def", "a.b", "with space"}
	var loaded []string
	for _, n := range names {
		if r.Intn(3) > 0 {
			loaded = append(loaded, n)
		}
	}
	policies := map[string][]string{}
	var requested []map[string]any
	for i := r.Intn(8); i > 0; i-- {
		n := names[r.Intn(len(names))]
		if r.Intn(4) == 0 {
			n = "missing-" + n
		}
		if _, ok := policies[n]; !ok {
			for j := r.Intn(3); j > 0; j-- {
				policies[n] = append(policies[n], fmt.Sprintf("p%d", r.Intn(4)))
			}
			if policies[n] == nil {
				policies[n] = []string{}
			}
		}
		requested = append(requested, map[string]any{"name": n, "policies": policies[n]})
	}
	if requested == nil {
		requested = []map[string]any{}
	}
	return loaded, requested
}

// requireSameRender requires the old and shipped templates to render input alike. valid says
// the input is one both should render without error, so a failure in both is not a match.
func requireSameRender(t *testing.T, c joinCase, version cuecontext.EvalVersion, old, shipped, input string, valid bool) {
	t.Helper()
	for _, path := range c.paths {
		want := observe(version, old+input, path)
		got := observe(version, shipped+input, path)
		if valid {
			require.False(t, isErrorMarker(want), "%s of the old template fails for input %s: %s", path, input, want)
		}
		require.Equal(t, want, got, "%s differs for input %s", path, input)
	}
}

// deploy-components reports the same missing components, and deploys the same components with
// the same policies in the same order, as before.
func TestDeployComponentsMatchesOldTemplate(t *testing.T) {
	old, shipped := deployComponents.sources(t)
	r := rand.New(rand.NewSource(30))
	inputs := []string{
		deployInput(t, []string{}, []map[string]any{}),
		deployInput(t, []string{"web"}, []map[string]any{{"name": "web", "policies": []string{"p1"}}}),
		deployInput(t, []string{"web"}, []map[string]any{{"name": "nope", "policies": []string{}}, {"name": "nope", "policies": []string{}}}),
		// Different policies for one name conflict, before and after.
		deployInput(t, []string{"web"}, []map[string]any{{"name": "web", "policies": []string{"a"}}, {"name": "web", "policies": []string{"b"}}}),
	}
	for i := 0; i < 60; i++ {
		loaded, requested := randomDeploy(r)
		inputs = append(inputs, deployInput(t, loaded, requested))
	}
	for evalName, version := range evaluators {
		t.Run(evalName, func(t *testing.T) {
			for _, in := range inputs {
				requireSameRender(t, deployComponents, version, old, shipped, in, false)
			}
		})
	}
}

// Before the workflow loads the components, deploy-components reports none of them missing (it
// would fail the step) and deploys nothing.
func TestDeployComponentsWaitsForTheLoad(t *testing.T) {
	_, shipped := deployComponents.sources(t)
	in := deployInput(t, nil, []map[string]any{{"name": "web", "policies": []string{}}})
	for evalName, version := range evaluators {
		t.Run(evalName, func(t *testing.T) {
			v := cuecontext.New(cuecontext.EvaluatorVersion(version)).CompileString(shipped + in)
			require.NoError(t, v.Err(), "the template itself must compile")
			msg := v.LookupPath(cue.ParsePath("template.validateComponents.$params.message"))
			_, err := msg.String()
			require.Error(t, err, "the step fails before the components load")
			deploy := v.LookupPath(cue.ParsePath("template.deploy.web"))
			require.False(t, deploy.Exists() && deploy.Err() == nil, "the step deploys before the components load")
		})
	}
}

// componentInput is an Application status reporting services, read by vela-component for
// component "web" in cluster "local".
func componentInput(t *testing.T, services []map[string]any) string {
	t.Helper()
	return "\ntemplate: parameter: {app: \"shop\", component: \"web\"}\ncontext: {namespace: \"default\", appNamespace: \"default\"}\n" +
		"template: _app: $returns: status: services: " + toJSON(t, services) + "\n"
}

func randomTraits(r *rand.Rand, n int) []map[string]any {
	types := []string{"gateway", "scaler", "0", "_hidden", "#def", "a.b"}
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = map[string]any{"type": types[r.Intn(len(types))], "healthy": r.Intn(2) == 0, "message": fmt.Sprintf("m%d", i)}
	}
	return out
}

// vela-component reports the first trait of each type, as before.
func TestVelaComponentMatchesOldTemplate(t *testing.T) {
	old, shipped := velaComponent.sources(t)
	r := rand.New(rand.NewSource(30))
	inputs := []string{
		componentInput(t, []map[string]any{}),
		componentInput(t, []map[string]any{{"name": "web", "healthy": true}}),
	}
	for i := 0; i < 40; i++ {
		inputs = append(inputs, componentInput(t, []map[string]any{
			{"name": "other", "healthy": true, "traits": randomTraits(r, 3)},
			{"name": "web", "healthy": true, "traits": randomTraits(r, r.Intn(15))},
		}))
	}
	for evalName, version := range evaluators {
		t.Run(evalName, func(t *testing.T) {
			for _, in := range inputs {
				requireSameRender(t, velaComponent, version, old, shipped, in, true)
			}
		})
	}
}

func appInput(t *testing.T, services []map[string]any) string {
	t.Helper()
	return "\ntemplate: parameter: name: \"shop\"\ncontext: {namespace: \"default\", appNamespace: \"default\"}\n" +
		"template: _app: $returns: status: {status: \"running\", services: " + toJSON(t, services) + "}\n"
}

func randomServices(r *rand.Rand, n int, names []string) []map[string]any {
	clusters := []string{"", "local", "eu", "us", "0"}
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = map[string]any{"name": names[r.Intn(len(names))], "healthy": r.Intn(3) > 0, "message": fmt.Sprintf("m%d", i), "namespace": "ns"}
		if c := clusters[r.Intn(len(clusters))]; c != "" {
			out[i]["cluster"] = c
		}
	}
	return out
}

// vela-app groups placements by component, in order, as before.
func TestVelaAppMatchesOldTemplate(t *testing.T) {
	old, shipped := velaApp.sources(t)
	r := rand.New(rand.NewSource(30))
	names := []string{"web", "db", "0", "_hidden", "#def", "a.b", "with space"}
	inputs := []string{appInput(t, []map[string]any{})}
	for i := 0; i < 40; i++ {
		// Distinct clusters per component, as an Application reports them.
		services := randomServices(r, r.Intn(15), names)
		seen := map[string]bool{}
		var unique []map[string]any
		for _, s := range services {
			// vela-app places a service with no cluster in "local", so the two are one placement.
			cluster := s["cluster"]
			if cluster == nil {
				cluster = "local"
			}
			key := fmt.Sprint(s["name"], "/", cluster)
			if !seen[key] {
				seen[key] = true
				unique = append(unique, s)
			}
		}
		if unique == nil {
			unique = []map[string]any{}
		}
		inputs = append(inputs, appInput(t, unique))
	}
	for evalName, version := range evaluators {
		t.Run(evalName, func(t *testing.T) {
			for _, in := range inputs {
				requireSameRender(t, velaApp, version, old, shipped, in, true)
			}
		})
	}
}

// Each definition renders tens of thousands of entries within the budget.
func TestJoinsScale(t *testing.T) {
	if testing.Short() {
		t.Skip("renders large lists")
	}
	r := rand.New(rand.NewSource(30))

	// deploy-components renders deployScaleComponents: the step's own output has a field per
	// component, which the older evaluator builds in time quadratic in their number whatever
	// the template does, so 20000 would spend most of the budget on that alone. The
	// all-pairs template takes far longer than the budget at this size too.
	loaded := make([]string, deployScaleComponents)
	requested := make([]map[string]any, deployScaleComponents)
	for i := range loaded {
		loaded[i] = fmt.Sprintf("c%d", i)
		requested[i] = map[string]any{"name": fmt.Sprintf("c%d", deployScaleComponents-1-i), "policies": []string{"p"}}
	}
	// An Application's placements: the tenant chooses the components, the platform the
	// clusters, so many components over a few clusters.
	clusters := []string{"local", "eu", "us", "ap"}
	services := make([]map[string]any, dedupScaleEntries)
	for i := range services {
		services[i] = map[string]any{"name": fmt.Sprintf("s%d", i/len(clusters)), "cluster": clusters[i%len(clusters)],
			"healthy": r.Intn(3) > 0, "message": fmt.Sprintf("m%d", i), "namespace": "ns"}
	}

	cases := map[string]struct {
		c     joinCase
		input string
		path  string
	}{
		"deploy-components": {deployComponents, deployInput(t, loaded, requested), "template.deploy"},
		"vela-component":    {velaComponent, componentInput(t, []map[string]any{{"name": "web", "healthy": true, "traits": randomTraits(r, dedupScaleEntries)}}), "template.output"},
		"vela-app":          {velaApp, appInput(t, services), "template.output"},
	}
	for name, tc := range cases {
		_, shipped := tc.c.sources(t)
		src := shipped + tc.input
		for evalName, version := range evaluators {
			t.Run(name+"/"+evalName, func(t *testing.T) {
				withinBudget(t, func() error {
					v := cuecontext.New(cuecontext.EvaluatorVersion(version)).CompileString(src).LookupPath(cue.ParsePath(tc.path))
					if err := v.Err(); err != nil {
						return err
					}
					_, err := v.MarshalJSON()
					return err
				})
			})
		}
	}
}
