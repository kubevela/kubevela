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

package addoncratetest

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/appfile"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
)

func TestScenarioScopeIdentities(t *testing.T) {
	s := newScenarioScope("abcdef0123456789", "02", t.TempDir())
	for _, tc := range []struct{ original, want string }{
		{"default", "addon-crate-s02-abcdef0123456789"},
		{"widget-kit", "widget-kit-s02-abcdef0123456789"},
		{"crate-widget-kit", "crate-widget-kit-s02-abcdef0123456789"},
		{"widget-kit/v1/widget", "widget-kit-s02-abcdef0123456789/v1/widget-s02-abcdef0123456789"},
		{"widget-kit-v1-widget", "widget-kit-s02-abcdef0123456789-v1-widget-s02-abcdef0123456789"},
		{"widget-kit-v1-standard", "widget-kit-s02-abcdef0123456789-v1-standard"},
		{"widgets.kit.example.com", "widgets.s02-abcdef0123456789.kit.example.com"},
		{"kit.example.com/v1alpha1", "s02-abcdef0123456789.kit.example.com/v1alpha1"},
		{"default/platform-a", "addon-crate-s02-abcdef0123456789/platform-a"},
		{"vela-system/addon-widget-platform", "vela-system/addon-widget-platform-s02-abcdef0123456789"},
		{"/widget-platform", "/widget-platform-s02-abcdef0123456789"},
		{"e2e-addons/widget-platform", "e2e-addons/widget-platform-s02-abcdef0123456789"},
		{`type "widget" is ambiguous`, `type "widget-s02-abcdef0123456789" is ambiguous`},
		{"kit.example.com/labeled-by", "kit.example.com/labeled-by"},
		{"crate", "crate"},
		{"Ready:7/7", "Ready:7/7"},
		{"color", "color"},
	} {
		if got := s.Text(tc.original); got != tc.want {
			t.Errorf("Text(%q) = %q, want %q", tc.original, got, tc.want)
		}
	}
	if other := newScenarioScope("abcdef0123456789", "03", t.TempDir()); other.Text("note") == s.Text("note") || other.Namespace == s.Namespace || other.Group == s.Group {
		t.Fatal("scenarios share a namespace, API group or exported short name")
	}
	if other := newScenarioScope("fedcba9876543210", "02", t.TempDir()); other.Text("widget-kit") == s.Text("widget-kit") {
		t.Fatal("overlapping runs share a crate identity")
	}
}

func TestScopedCrateFixturesPreserveTopologyAndResolution(t *testing.T) {
	root := t.TempDir()
	scheme := runtime.NewScheme()
	if err := v1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).Build()
	for _, id := range []string{"02", "03"} {
		s := newScenarioScope("abcdef0123456789", id, root)
		if err := s.Materialize(testdataPath()); err != nil {
			t.Fatal(err)
		}
		parsed, err := pkgcrate.ParseCrateDir(s.Path("crates", "widget-kit-1.0.0"))
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Name != "widget-kit-s"+id+"-abcdef0123456789" || parsed.Version != "1.0.0" || len(parsed.Lines) != 3 {
			t.Fatalf("fixture identity/version/line topology changed: %+v", parsed)
		}
		app, err := crateservice.RenderApplication(parsed, "vela-system", nil)
		if err != nil {
			t.Fatal(err)
		}
		spec := app["spec"].(map[string]interface{})
		components := spec["components"].([]interface{})
		if len(components) != 5 {
			t.Fatalf("enabled tier count = %d, want 5", len(components))
		}
		for _, component := range components {
			objects := component.(map[string]interface{})["properties"].(map[string]interface{})["objects"].([]interface{})
			for _, raw := range objects {
				obj := raw.(map[string]interface{})
				if obj["kind"] != "ComponentDefinition" && obj["kind"] != "TraitDefinition" {
					continue
				}
				if obj["kind"] == "TraitDefinition" {
					var td v1beta1.TraitDefinition
					if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, &td); err != nil {
						t.Fatal(err)
					}
					if err := cli.Create(context.Background(), &td); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
	for _, id := range []string{"02", "03"} {
		ctx := oamutil.SetNamespaceInCtx(context.Background(), "vela-system")
		note := "note-s" + id + "-abcdef0123456789"
		wantFullName := "widget-kit-s" + id + "-abcdef0123456789/v1/" + note
		// A bare name never resolves to a crate-backed definition; the
		// refusal names the scoped definition by its Form 3 reference.
		if _, err := appfile.ResolveCrateType(ctx, cli, note, veltypes.TypeTrait); err == nil || !strings.Contains(err.Error(), wantFullName) {
			t.Fatalf("scoped Form 1 note resolution = %v, want an error naming %q", err, wantFullName)
		}
		if _, err := appfile.ResolveCrateType(ctx, cli, "labeler-s"+id+"-abcdef0123456789", veltypes.TypeTrait); err == nil {
			t.Fatal("intentional ambiguity across the two API lines was lost")
		}
	}
}

func TestScopedFixturesPreserveBrokenImportsAndInterpolation(t *testing.T) {
	s := newScenarioScope("abcdef0123456789", "14", t.TempDir())
	if err := s.Materialize(testdataPath()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bad-name", "bad-semver", "duplicate-line", "no-lines"} {
		original, originalErr := pkgcrate.ParseCrateDir(testdataPath("crates", "invalid", name))
		copy, copyErr := pkgcrate.ParseCrateDir(s.Path("crates", "invalid", name))
		if !reflect.DeepEqual(original, copy) || originalErr == nil || copyErr == nil || originalErr.Error() != copyErr.Error() {
			t.Fatalf("invalid fixture %s was changed: %v vs %v", name, originalErr, copyErr)
		}
	}
	data, err := os.ReadFile(s.Path("addons", "broken-imports-1.0.5", "crates", "_imports.cue"))
	if err != nil {
		t.Fatal(err)
	}
	v := cuecontext.New().CompileBytes(data)
	imports := v.LookupPath(cue.ParsePath("imports"))
	list, err := imports.List()
	if err != nil || !list.Next() {
		t.Fatalf("broken import no longer parses: %v", err)
	}
	sources := list.Value().LookupPath(cue.ParsePath("sources"))
	iter, err := sources.List()
	count := 0
	for err == nil && iter.Next() {
		count++
	}
	if count != 2 {
		t.Fatalf("broken import source count = %d, want 2", count)
	}
	parsed, err := pkgcrate.ParseCrateDir(s.Path("crates", "widget-kit-1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	for _, definition := range parsed.Lines["v1"].Definitions {
		if definition["kind"] != "TraitDefinition" {
			continue
		}
		var td v1beta1.TraitDefinition
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(definition, &td); err != nil {
			t.Fatal(err)
		}
		if td.Name != "note-s14-abcdef0123456789" {
			continue
		}
		v := cuecontext.New().CompileString(td.Spec.Schematic.CUE.Template + "\ncontext: name: \"demo\"\n")
		got, err := v.LookupPath(cue.ParsePath("outputs.note.metadata.name")).String()
		if err != nil || got != "demo-note" {
			t.Fatalf("CUE output interpolation changed: %q, %v", got, err)
		}
		return
	}
	t.Fatal("scoped note definition was not found")
}

func TestScenarioCleanupPreservesUnownedNamespace(t *testing.T) {
	gomega.RegisterTestingT(t)
	s := newScenarioScope("abcdef0123456789", "02", t.TempDir())
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: s.Namespace}},
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "do-not-delete", Namespace: s.Namespace}},
	).Build()
	previous := k8sClient
	k8sClient = cli
	t.Cleanup(func() { k8sClient = previous })
	s.cleanup(context.Background())
	if err := cli.Get(context.Background(), client.ObjectKey{Namespace: s.Namespace, Name: "do-not-delete"}, &v1beta1.Application{}); err != nil {
		t.Fatalf("cleanup removed another run's Application: %v", err)
	}
}

// Scoped definition names reach label values (the workload and trait type
// labels of what consumers render), which Kubernetes caps at 63 characters.
func TestScopedDefinitionNamesFitLabelValues(t *testing.T) {
	runID := strings.Repeat("f", 2*runIDBytes)
	names := append(append([]string{}, fixtureWidgetKitDefinitions...), fixtureWidgetKitInlineDefinitions...)
	names = append(names, "widget-kit-v1-gauge", "widget-kit-inline-v1-gauge", "gadget-kit-v1-gadget", "gadget-kit-v1-labeler",
		"gadget-kit-inline-v1-gadget", "gadget-kit-inline-v1-labeler", "probe-kit-v1-probe")
	for _, id := range scenarioIDs {
		s := newScenarioScope(runID, id, t.TempDir())
		for _, name := range names {
			if errs := validation.IsValidLabelValue(s.Text(name)); len(errs) != 0 {
				t.Errorf("scenario %s: %q is not a valid label value: %v", id, s.Text(name), errs)
			}
		}
	}
}

// Scenario 24's flow-kit renders its source, policy and step under their
// scoped installed names, with the source's cache key stamped for that name.
func TestScopedFlowKitRendersEveryKind(t *testing.T) {
	s := newScenarioScope("abcdef0123456789", "24", t.TempDir())
	if err := s.Materialize(testdataPath()); err != nil {
		t.Fatal(err)
	}
	parsed, err := pkgcrate.ParseCrateDir(s.Path("addons", "flow-suite-1.0.0", "crates", "flow-kit"))
	if err != nil {
		t.Fatal(err)
	}
	app, err := crateservice.RenderApplication(parsed, s.Namespace, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"SourceDefinition":       s.Text("flow-kit-v1-flow-config"),
		"PolicyDefinition":       s.Text("flow-kit-v1-flow-tag"),
		"WorkflowStepDefinition": s.Text("flow-kit-v1-flow-note"),
	}
	got := map[string]string{}
	for _, component := range app["spec"].(map[string]interface{})["components"].([]interface{}) {
		properties, _ := component.(map[string]interface{})["properties"].(map[string]interface{})
		objects, _ := properties["objects"].([]interface{})
		for _, raw := range objects {
			obj := raw.(map[string]interface{})
			kind, _ := obj["kind"].(string)
			if _, ok := want[kind]; !ok {
				continue
			}
			got[kind] = obj["metadata"].(map[string]interface{})["name"].(string)
			if kind == "SourceDefinition" {
				var sd v1beta1.SourceDefinition
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, &sd); err != nil {
					t.Fatal(err)
				}
				if key := sourceCacheKey(sd.Spec.Schematic.CUE.Template); !strings.HasPrefix(key, sd.Name+"-") {
					t.Errorf("source cache key %q does not begin with %q", key, sd.Name)
				}
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rendered definitions = %v, want %v", got, want)
	}
}

// Scenario 25's crate lines and module import name the scoped module, and the
// module fixture publishes under that name.
func TestScopedModuleLinesNameTheScopedModule(t *testing.T) {
	s := newScenarioScope("abcdef0123456789", "25", t.TempDir())
	if err := s.Materialize(testdataPath()); err != nil {
		t.Fatal(err)
	}
	module := s.Text("mod-defs")
	parsed, err := pkgcrate.ParseCrateDir(s.Path("crates", "mod-kit-1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	for line, version := range map[string]string{"v1": "1.0.0", "v2": "2.0.0"} {
		if src := parsed.Lines[line].Source; src == nil || src.Name != module || src.Version != version {
			t.Errorf("mod-kit line %s source = %+v, want %s@%s", line, src, module, version)
		}
	}
	pkg, err := pkgaddon.LoadLocalInstallPackage("mod-suite", s.Path("addons", "mod-suite-1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if len(pkg.Imports) != 2 || pkg.Imports[1].Crate != s.Text("mod-import") || pkg.Imports[1].Modules["v2"].Name != module {
		t.Errorf("mod-suite imports = %+v, want mod-import's lines naming %s", pkg.Imports, module)
	}
	data, err := os.ReadFile(s.Path("modules", "mod-defs-2.0.0", pkgcrate.ModuleFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "name: "+module) {
		t.Errorf("module.yaml does not name %s:\n%s", module, data)
	}
}

// Scenario 30's DefKit crates keep their Go source and type through the
// scope, under the scoped crate names.
func TestScopedDefKitCratesKeepTheirGo(t *testing.T) {
	s := newScenarioScope("abcdef0123456789", "30", t.TempDir())
	if err := s.Materialize(testdataPath()); err != nil {
		t.Fatal(err)
	}
	parsed, err := pkgcrate.ParseCrateDir(s.Path("crates", "dk-kit-1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Name != s.Text("dk-kit") || parsed.Type != pkgcrate.TypeDefKit || parsed.Lines["v1"].GoPackage != "v1" {
		t.Errorf("dk-kit = %s %s, line v1 Go package %q; want the scoped DefKit crate with a Go line", parsed.Name, parsed.Type, parsed.Lines["v1"].GoPackage)
	}
	pkg, err := pkgaddon.LoadLocalInstallPackage("dk-suite", s.Path("addons", "dk-suite-1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if len(pkg.InlineCrates) != 1 || pkg.InlineCrates[0].Name != s.Text("dk-inline") || pkg.InlineCrates[0].Type != pkgcrate.TypeDefKit {
		t.Errorf("dk-suite inline crates = %+v, want the scoped DefKit crate dk-inline", pkg.InlineCrates)
	}
	if len(pkg.Imports) != 1 || pkg.Imports[0].Crate != s.Text("dk-kit") {
		t.Errorf("dk-suite imports = %+v, want %s", pkg.Imports, s.Text("dk-kit"))
	}
}

// Scenario 33's addon passes its scoped crate a tier the crate's schema
// checks, and param-kit 2.0.0 keeps the v2 line its consumer uses with the
// auxiliary object 1.0.0 installed it with.
func TestScopedParamKitChecksAndKeeps(t *testing.T) {
	ctx := context.Background()
	s := newScenarioScope("abcdef0123456789", "33", t.TempDir())
	if err := s.Materialize(testdataPath()); err != nil {
		t.Fatal(err)
	}
	pkg, err := pkgaddon.LoadLocalInstallPackage("param-suite", s.Path("addons", "param-suite-1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	v1, err := pkgcrate.ParseCrateDir(s.Path("crates", "param-kit-1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(_ context.Context, registry, name, version string) (*pkgcrate.Crate, error) {
		if registry != crateRegistryName || name != s.Text("param-kit") || version != "1.0.0" {
			t.Errorf("fetched %s/%s@%s", registry, name, version)
		}
		return v1, nil
	}
	for tier, want := range map[string]string{
		"premium": "",
		"gold":    "addon " + s.Text("param-suite") + ": crate " + s.Text("param-kit") + " parameters: tier: ",
	} {
		planned, err := pkgaddon.PlanFor(ctx, pkg, map[string]any{"tier": tier})
		if err != nil {
			t.Fatal(err)
		}
		_, err = pkgaddon.CheckImportedCrateParameters(ctx, planned, fetch)
		switch {
		case err == nil && want != "":
			t.Errorf("tier %s: accepted, want %q", tier, want)
		case err != nil && (want == "" || !strings.HasPrefix(err.Error(), want)):
			t.Errorf("tier %s: %v, want %q", tier, err, want)
		}
	}

	last, err := crateservice.RenderApplication(v1, s.Namespace, nil)
	if err != nil {
		t.Fatal(err)
	}
	var held []pkgcrate.Installed
	for _, component := range last["spec"].(map[string]interface{})["components"].([]interface{}) {
		if component.(map[string]interface{})["name"] == s.Text("param-kit-v2-defs") {
			obj := component.(map[string]interface{})["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
			held = append(held, pkgcrate.Installed{Line: "v2", Member: "dial", Object: obj, Used: true})
		}
	}
	held = append(held, crateservice.InstalledAuxiliary(last, s.Text("param-kit"))...)
	v2, err := pkgcrate.ParseCrateDir(s.Path("crates", "param-kit-2.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	app, err := crateservice.RenderInstall(ctx, v2, held, pkgcrate.Install{Namespace: s.Namespace}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, component := range app["spec"].(map[string]interface{})["components"].([]interface{}) {
		names = append(names, component.(map[string]interface{})["name"].(string))
	}
	want := []string{s.Text("param-kit-v1-defs"), s.Text("param-kit-v2-aux"), s.Text("param-kit-v2-defs")}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("param-kit 2.0.0 renders %v, want %v", names, want)
	}
}
