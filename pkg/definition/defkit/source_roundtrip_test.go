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

package defkit_test

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	defast "github.com/oam-dev/kubevela/pkg/definition/ast"
	"github.com/oam-dev/kubevela/pkg/definition/cuetest"
	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

const shippedSources = "../../../vela-templates/definitions/internal/source"

// velaAppSource rebuilds the shipped vela-app source.
func velaAppSource() *defkit.SourceDefinition {
	return defkit.NewSource("vela-app").
		Description("The status of another KubeVela Application - phase, overall health, workflow state, and per-component status broken down by the cluster each is placed in; for a crate's Application, the crate version, the registry, range and revision it was read at, which of its lines installed and the definition module each line was read from. It reads the Application's status, and a crate Application's labels and annotations; never its spec.").
		WithImports("encoding/json", "vela/kube").
		Schema(
			defkit.String("name"),
			defkit.String("namespace"),
			defkit.String("phase"),
			defkit.Bool("healthy"),
			defkit.String("revision").Optional(),
			defkit.Map("workflow").WithFields(
				defkit.String("mode"),
				defkit.String("phase"),
				defkit.Bool("suspend"),
				defkit.Bool("terminated"),
				defkit.Bool("finished"),
				defkit.String("message"),
			).Optional(),
			defkit.Array("components").Of(defkit.ParamTypeString),
			defkit.Array("clusters").Of(defkit.ParamTypeString),
			defkit.Map("crate").WithFields(
				defkit.String("name"),
				defkit.String("version"),
				defkit.Map("lines").Of(defkit.ParamTypeBool),
				defkit.Map("lineSources").OfObject(
					defkit.String("name"),
					defkit.String("version"),
					defkit.String("registry").Optional(),
					defkit.String("range").Optional(),
					defkit.String("revision").Optional(),
				),
				defkit.Object("origin").WithFields(
					defkit.String("name"),
					defkit.String("version"),
					defkit.String("registry").Optional(),
					defkit.String("range").Optional(),
					defkit.String("revision").Optional(),
				).Optional(),
			).Optional(),
			defkit.Map("services").OfObject(
				defkit.Bool("healthy"),
				defkit.Map("clusters").OfObject(
					defkit.Bool("healthy"),
					defkit.String("message"),
					defkit.String("namespace"),
				),
			),
		).
		StorageTTL("1m").
		OnStaleFailure(defkit.StaleFail).
		Params(
			defkit.String("name").Description("Name of the Application to read"),
			defkit.String("namespace").Optional().Description("Namespace it lives in. Defaults to the consuming Application's own."),
		).
		TemplateBody(`_ns: [
	if parameter.namespace != _|_ {parameter.namespace},
	// The consuming Application's namespace, not the one its component is placed in.
	context.appNamespace,
][0]

_app: kube.#Get & {
	$params: resource: {
		apiVersion: "core.oam.dev/v1beta1"
		kind:       "Application"
		metadata: {
			name:      parameter.name
			namespace: _ns
		}
	}
}

_status: *_app.$returns.status | {}
_labels: *_app.$returns.metadata.labels | {}
_annos: *_app.$returns.metadata.annotations | {}
_services: *_status.services | []

_placed: [for s in _services {
	name: s.name
	cluster: [if (*s.cluster | "") != "" {*s.cluster | ""}, "local"][0]
	healthy:   s.healthy
	message:   *s.message | ""
	namespace: *s.namespace | ""
}]

// Each component's placements in order, keyed by name and then position, so a
// component's are found without scanning every placement.
_placedByName: {for i, p in _placed {"\(p.name)": "\(i)": p}}
_names: [for n, _ in _placedByName {n}]
// Keyed to true, not to p.cluster: a key every placement in a cluster sets to a
// computed value costs the evaluator quadratic time in their number.
_clusters: [for c, _ in {for p in _placed {"\(p.cluster)": true}} {c}]

output: {
	name:      parameter.name
	namespace: _ns
	phase:     *_status.status | "unknown"
	healthy: len(_services) > 0 && len([for s in _services if !s.healthy {s}]) == 0
	if _status.latestRevision != _|_ {
		revision: _status.latestRevision.name
	}
	if _status.workflow != _|_ {
		workflow: {
			mode:       *_status.workflow.mode | ""
			phase:      *_status.workflow.status | "unknown"
			suspend:    *_status.workflow.suspend | false
			terminated: *_status.workflow.terminated | false
			finished:   *_status.workflow.finished | false
			message:    *_status.workflow.message | ""
		}
	}
	if _labels["definition.oam.dev/crate"] != _|_ {
		crate: {
			name:    _labels["definition.oam.dev/crate"]
			// definition.oam.dev/crate-version is 1.12.0-alpha.3's spelling of
			// crates.oam.dev/version, read until v1.13.
			version: [
				if _annos["crates.oam.dev/version"] != _|_ {_annos["crates.oam.dev/version"]},
				if _annos["definition.oam.dev/crate-version"] != _|_ {_annos["definition.oam.dev/crate-version"]},
				"",
			][0]
			lines: [
				if _annos["crates.oam.dev/lines"] != _|_ {json.Unmarshal(_annos["crates.oam.dev/lines"])},
				{},
			][0]
			lineSources: [
				if _annos["crates.oam.dev/line-sources"] != _|_ {json.Unmarshal(_annos["crates.oam.dev/line-sources"])},
				{},
			][0]
			if _annos["crates.oam.dev/origin"] != _|_ {
				origin: json.Unmarshal(_annos["crates.oam.dev/origin"])
			}
		}
	}
	components: _names
	clusters:   _clusters
	services: {
		for n, placements in _placedByName {
			"\(n)": {
				healthy: len([for _, p in placements if !p.healthy {p}]) == 0
				clusters: {
					for _, p in placements {
						"\(p.cluster)": {
							healthy:   p.healthy
							message:   p.message
							namespace: p.namespace
						}
					}
				}
			}
		}
	}
}`)
}

// definitionShape is a definition file reduced to what it means: its imports,
// its header as a value, and each template field as CUE formats it, comments
// included, keyed by label so field order does not count.
type definitionShape struct {
	imports  []string
	header   string
	template map[string]string
}

func shapeOf(src string) definitionShape {
	f, err := parser.ParseFile("-", src, parser.ParseComments)
	Expect(err).NotTo(HaveOccurred(), src)
	shape := definitionShape{template: map[string]string{}}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.ImportDecl:
			for _, spec := range d.Specs {
				path, err := strconv.Unquote(spec.Path.Value)
				Expect(err).NotTo(HaveOccurred())
				shape.imports = append(shape.imports, path)
			}
		case *ast.Field:
			if defast.GetFieldLabel(d.Label) != "template" {
				bs, err := format.Node(&ast.File{Decls: []ast.Decl{d}})
				Expect(err).NotTo(HaveOccurred())
				header := cuecontext.New().CompileBytes(bs)
				Expect(header.Err()).NotTo(HaveOccurred())
				js, err := header.MarshalJSON()
				Expect(err).NotTo(HaveOccurred())
				shape.header = string(js)
				continue
			}
			for _, elt := range d.Value.(*ast.StructLit).Elts {
				field, ok := elt.(*ast.Field)
				Expect(ok).To(BeTrue(), "template holds only fields")
				bs, err := format.Node(field, format.Simplify())
				Expect(err).NotTo(HaveOccurred())
				shape.template[defast.GetFieldLabel(field.Label)] = string(bs)
			}
		}
	}
	sort.Strings(shape.imports)
	return shape
}

var _ = Describe("SourceDefinition round trip", func() {
	sources := []TableEntry{
		Entry("vela-app", "vela-app", velaAppSource()),
		Entry("configmap-local", "configmap-local", configMapSource()),
	}

	DescribeTable("rebuilds a shipped source",
		func(name string, src *defkit.SourceDefinition) {
			shipped, err := os.ReadFile(filepath.Join(shippedSources, name+".cue"))
			Expect(err).NotTo(HaveOccurred())
			want, got := shapeOf(string(shipped)), shapeOf(src.ToCue())
			Expect(got.imports).To(Equal(want.imports))
			Expect(got.header).To(MatchJSON(want.header))
			Expect(got.template).To(HaveLen(len(want.template)))
			for label, field := range want.template {
				Expect(got.template).To(HaveKeyWithValue(label, field), "template field %s", label)
			}
		},
		sources,
	)

	DescribeTable("passes the shipped source's own tests",
		func(name string, src *defkit.SourceDefinition) {
			if os.Getenv("KUBEBUILDER_ASSETS") == "" {
				Skip("source tests need envtest's binaries (KUBEBUILDER_ASSETS)")
			}
			// the cases run against a local API server with the chart's CRDs
			cuetest.ExecClusterOptions.CRDs = []string{"../../../charts/vela-core/crds"}
			DeferCleanup(func() {
				cuetest.ExecClusterOptions.CRDs = nil
				Expect(cuetest.StopExecCluster()).To(Succeed())
			})
			dir := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(dir, name+".cue"), []byte(src.ToCue()), 0o600)).To(Succeed())
			cases, err := os.ReadFile(filepath.Join(shippedSources, name+"_test.cue"))
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(dir, name+"_test.cue"), cases, 0o600)).To(Succeed())
			suites, err := cuetest.Load(dir)
			Expect(err).NotTo(HaveOccurred())
			Expect(suites).To(HaveLen(1))
			Expect(suites[0].Err).NotTo(HaveOccurred())
			var run []*cuetest.Case
			for _, c := range suites[0].Cases {
				if !c.Pending {
					run = append(run, c)
				}
			}
			Expect(run).NotTo(BeEmpty())
			for i, o := range suites[0].Evaluate(run, cuetest.RunOptions{}) {
				Expect(o.Failures).To(BeEmpty(), run[i].Name)
			}
		},
		sources,
	)
})
