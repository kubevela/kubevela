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

package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/validation"

	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const (
	crateInitPathFlag     = "path"
	crateInitTypeFlag     = "type"
	crateInitGoModuleFlag = "go-module"

	// crateNamePlaceholder is substituted with the crate name in every template.
	crateNamePlaceholder = "__CRATE__"
)

type crateInitOptions struct {
	name string
	path string
	// typ is the crate type, cue or defkit.
	typ string
	// goModule is a DefKit crate's Go module path.
	goModule string
}

// scaffoldFile is one file written into the crate directory, kept in order so
// the printed tree is deterministic.
type scaffoldFile struct {
	rel     string
	content string
}

// NewCrateInitCommand returns the vela crate init command. It scaffolds a
// valid, ready-to-edit crate directory: the crate identity, the v1 API
// line, a definition, and empty auxiliary/ directories documented by a
// README, then validates the result against the crate parser so the
// skeleton always parses.
func NewCrateInitCommand(_ common.Args, _ cmdutil.IOStreams) *cobra.Command {
	o := &crateInitOptions{}
	cmd := &cobra.Command{
		Use:   "init <name>",
		Short: "Scaffold a new crate.",
		Long:  "Scaffold a valid, ready-to-edit crate directory with placeholder content and TODO markers, so you start from a working skeleton instead of assembling the layout by hand.",
		Example: `  Scaffold a crate named s3 in the current directory:
	vela crate init s3

  Scaffold under a chosen directory:
	vela crate init s3 --path ./crates

  Scaffold a DefKit crate, whose lines are defkit Go packages:
	vela crate init s3 --type defkit --go-module github.com/myorg/s3-crate`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.name = args[0]
			return o.run(cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&o.path, crateInitPathFlag, ".", "Directory to create the <name>/ crate directory under.")
	cmd.Flags().StringVar(&o.typ, crateInitTypeFlag, pkgcrate.TypeCUE, "The crate type: cue (definitions as CUE files) or defkit (each line a defkit Go package, compiled to CUE by vela crate publish).")
	cmd.Flags().StringVar(&o.goModule, crateInitGoModuleFlag, "", "A DefKit crate's Go module path. Empty is example.com/<name>.")
	return cmd
}

// run validates the name, guards an existing non-empty directory, writes the
// scaffold, and validates it against the crate parser.
func (o *crateInitOptions) run(out io.Writer) error {
	if errs := validation.IsDNS1123Label(o.name); len(errs) > 0 {
		return fmt.Errorf("invalid crate name %q: %s", o.name, errs[0])
	}
	if o.path == "" {
		o.path = "."
	}
	if o.typ == "" {
		o.typ = pkgcrate.TypeCUE
	}
	if o.typ != pkgcrate.TypeCUE && o.typ != pkgcrate.TypeDefKit {
		return fmt.Errorf("--%s must be %s or %s, not %q", crateInitTypeFlag, pkgcrate.TypeCUE, pkgcrate.TypeDefKit, o.typ)
	}
	if o.goModule == "" {
		o.goModule = "example.com/" + o.name
	}

	target := filepath.Join(o.path, o.name)
	nonEmpty, err := dirExistsNonEmpty(target)
	if err != nil {
		return err
	}
	if nonEmpty {
		return fmt.Errorf("target directory %q already exists and is not empty; choose a different --path or clear the directory", target)
	}

	files, auxDirs := scaffoldFiles(o.name), crateAuxiliaryDirs()
	if o.typ == pkgcrate.TypeDefKit {
		files, auxDirs = defkitScaffoldFiles(o.name, o.goModule), nil
	}
	for _, f := range files {
		full := filepath.Join(target, f.rel)
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o750); mkErr != nil {
			return fmt.Errorf("create directory for %s: %w", f.rel, mkErr)
		}
		if wErr := os.WriteFile(full, []byte(f.content), 0o600); wErr != nil {
			return fmt.Errorf("write %s: %w", f.rel, wErr)
		}
	}

	for _, d := range auxDirs {
		if mkErr := os.MkdirAll(filepath.Join(target, d), 0o750); mkErr != nil {
			return fmt.Errorf("create directory %s: %w", d, mkErr)
		}
	}

	// The shipped scaffold must always be a valid skeleton. A parse failure here
	// is a bug in these templates, not the author's input, so fail loudly.
	if _, err := pkgcrate.ParseCrateDir(target); err != nil {
		return fmt.Errorf("scaffolded crate failed validation (this is a bug in the init templates): %w", err)
	}

	printGuidance(out, o.name, target, files, auxDirs, o.typ)
	return nil
}

// dirExistsNonEmpty reports whether path exists and is a non-empty directory. A
// missing path is not an error (returns false). An existing non-directory path
// counts as non-empty, so init refuses to write over it.
func dirExistsNonEmpty(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if !info.IsDir() {
		return true, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, err
	}
	return len(entries) > 0, nil
}

// scaffoldFiles returns the crate skeleton for the given name, in write order.
func scaffoldFiles(name string) []scaffoldFile {
	sub := func(s string) string { return strings.ReplaceAll(s, crateNamePlaceholder, name) }
	return []scaffoldFile{
		{rel: "_crate.cue", content: sub(crateCUETemplate)},
		{rel: "README.md", content: sub(readmeTemplate)},
		{rel: filepath.Join("v1", "_version.cue"), content: versionCUETemplate},
		{rel: filepath.Join("v1", "definitions", "example.cue"), content: sub(definitionCUETemplate)},
	}
}

// crateAuxiliaryDirs are the empty auxiliary directories init creates
// alongside the scaffold files.
func crateAuxiliaryDirs() []string {
	return []string{"auxiliary", filepath.Join("v1", "auxiliary")}
}

// printGuidance prints the created tree and the next step for the author.
func printGuidance(out io.Writer, name, target string, files []scaffoldFile, auxDirs []string, typ string) {
	fmt.Fprintf(out, "Scaffolded crate %q at %s:\n", name, target)
	for _, f := range files {
		fmt.Fprintf(out, "  %s\n", filepath.Join(name, f.rel))
	}
	for _, d := range auxDirs {
		fmt.Fprintf(out, "  %s/ (empty, see README.md)\n", filepath.Join(name, d))
	}
	fmt.Fprintf(out, "\nNext steps:\n")
	if typ == pkgcrate.TypeDefKit {
		fmt.Fprintf(out, "  1. Run go mod tidy in %s, then edit the TODO markers in _crate.cue and v1/%s.go.\n", target, name)
		fmt.Fprintf(out, "  2. Test it with: vela def test %s (compiles the Go lines on this machine)\n", target)
		fmt.Fprintf(out, "  3. Publish it (vela crate publish compiles the Go to CUE) and install with: vela crate deploy %s\n", name)
		return
	}
	fmt.Fprintf(out, "  1. Edit the TODO markers in _crate.cue (version, description, owners), and rename v1/definitions/example.cue to your capability.\n")
	fmt.Fprintf(out, "  2. If your crate needs infrastructure, add it under auxiliary/ and v1/auxiliary/ (see README.md).\n")
	fmt.Fprintf(out, "  3. Publish it, then install with: vela crate deploy %s\n", name)
}

const crateCUETemplate = `crate:       "__CRATE__"
version:     "0.1.0"                                  // TODO: your crate's semver (major.minor.patch)
description: "TODO: one-line description of __CRATE__"
owners: ["TODO-your-team"]                            // TODO: the team(s) that own this crate
`

const versionCUETemplate = `apiVersion: "v1"
enabled:    true
`

const definitionCUETemplate = `// TODO: rename this file and the "example" key below to the capability this
// crate offers (for example "bucket"). The key becomes the definition's
// metadata.name, and the crate installs it as <crate>-<apiVersion>-<capability>.
// See README.md for what a ComponentDefinition needs.
"example": {
	type: "component"
}

template: {
	// TODO: define what this capability creates.
	output: {}
}
`

const readmeTemplate = `# __CRATE__

This crate was scaffolded by "vela crate init". It follows the layout the
crate parser expects:

  __CRATE__/
    _crate.cue              crate identity: name, version, description, owners
    README.md                this file
    auxiliary/                crate-wide auxiliary objects (currently empty)
    v1/
      _version.cue           this API line's identity: apiVersion, enabled
      auxiliary/              v1-only auxiliary objects (currently empty)
      definitions/
        example.cue          rename to your capability, e.g. bucket.cue

## What goes in auxiliary/

auxiliary/ (crate-wide) and v1/auxiliary/ (this line only) hold whatever
Kubernetes objects your crate needs to install alongside its capability
definitions, before consumers can use type: __CRATE__-v1-<capability>.
Neither is required: leave a folder empty if your crate has no infrastructure
to install.

Where to put things:

- auxiliary/ - objects shared by every API line.
- v1/auxiliary/ - objects specific to this line only.

File format:

- A file may be .yaml, .yml, or .cue.
- A .yaml file is a plain Kubernetes object (apiVersion, kind, metadata, ...),
  the same shape you would kubectl apply. One file can hold several objects
  separated by "---", the same as a normal manifest.
- A .cue file is a single plain object at its root.
- Every file in a scope is installed.

Where it installs:

- An auxiliary object goes where the installer places the crate: every
  cluster, the hub included, unless they name clusters.
- A file in auxiliary/hub/ or v1/auxiliary/hub/ stays on the hub only. So
  does every object when _crate.cue or v1/_version.cue sets placement: "hub".
- Definitions always stay on the hub.

When a tier is ready:

- The line's definitions install once its auxiliary objects, and the
  crate's, are ready on every cluster they go to, not just applied.
  Readiness is kstatus's, the rules kubectl and Flux use.
- kstatus calls a kind it has no rules for ready as soon as it exists, even
  before its controller has reported anything. Set kstatus: strict: true in
  _crate.cue or v1/_version.cue to wait for Ready=True, Established=True
  or a caught-up observedGeneration instead, or kstatus: enabled: false to
  install the definitions as soon as the objects are applied.
- Mark an object that never reports readiness to leave it out, with a
  comment at the top of its YAML document or CUE file:

    # +kstatus=exclude
    apiVersion: apiextensions.crossplane.io/v1
    kind: Composition

## What goes in v1/definitions/

Each file here is a capability this API line offers to consumers, as a
KubeVela ComponentDefinition. The definition's name comes from its own
content, not the filename: the crate installs it as
__CRATE__-v1-<capability>, where <capability> is the top-level key inside
the file. Add one file per capability; a line with no files here is not valid
unless it names a definition module (below), since every line must offer at
least one capability.

A ComponentDefinition CUE file needs two things:

- A top-level key (its name) whose value sets type: "component".
- A template: {...} block with at least one field, typically an output:
  {...} describing what this capability creates and a parameter: {...}
  block for what a consumer of it sets.

The scaffolded example.cue has the smallest shape that satisfies both; fill
in the output and parameter to match what your capability actually
provisions.

## A line from a definition module

A line can install a published definition module as its own definitions,
instead of, or as well as, files under definitions/. Name it in the line's
_version.cue:

  apiVersion: "v2"
  source: {
    name:      "kit-defs" // published with: vela def publish-module ./defs
    version:   "2.3.0"    // a version, or a range such as "~2.3.0" resolved when the crate installs
    registry?: "catalog"  // default: the registry the crate is fetched from
  }

The module is fetched when the crate installs and its definitions install as
the line's, as __CRATE__-v2-<name>. Two lines can name two versions of one
module. A name the line's files and its module both define is refused.

## Next steps

1. Fill in the TODOs in _crate.cue (version, description, owners).
2. Add your capability definition(s) under v1/definitions/ (rename
   example.cue to the capability it defines).
3. If your crate needs infrastructure, add the objects under auxiliary/
   and v1/auxiliary/ as described above.
4. Publish it, then install with: vela crate deploy __CRATE__
`

// defkitScaffoldFiles returns a DefKit crate skeleton: a Go module whose line
// v1 is a defkit package declaring one component named after the crate.
func defkitScaffoldFiles(name, goModule string) []scaffoldFile {
	sub := func(s string) string {
		return strings.NewReplacer(crateNamePlaceholder, name, "__FUNC__", toCamelCase(name)).Replace(s)
	}
	return []scaffoldFile{
		{rel: "_crate.cue", content: sub(defkitCrateCUETemplate)},
		{rel: "go.mod", content: generateGoMod(initModuleOptions{goModule: goModule})},
		{rel: filepath.Join("v1", "_version.cue"), content: versionCUETemplate},
		{rel: filepath.Join("v1", name+".go"), content: sub(defkitComponentTemplate)},
	}
}

const defkitCrateCUETemplate = `crate:       "__CRATE__"
version:     "0.1.0"                                  // TODO: your crate's semver (major.minor.patch)
type:        "defkit"                                 // each v<N>/ is a defkit Go package
description: "TODO: one-line description of __CRATE__"
owners: ["TODO-your-team"]                            // TODO: the team(s) that own this crate
`

const defkitComponentTemplate = `// Package v1 is line v1 of the __CRATE__ crate. Each function returning a
// defkit definition is one definition of the line; the crate installs it as
// __CRATE__-v1-<name>.
package v1

import (
	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

// __FUNC__ is the __CRATE__ component.
func __FUNC__() *defkit.ComponentDefinition {
	image := defkit.String("image").Description("TODO: the container image")
	return defkit.NewComponent("__CRATE__").
		Description("TODO: describe the __CRATE__ component").
		Workload("apps/v1", "Deployment").
		Params(image).
		Template(func(tpl *defkit.Template) {
			tpl.Output(defkit.NewResource("apps/v1", "Deployment").
				Set("spec.selector.matchLabels.app", defkit.VelaCtx().Name()).
				Set("spec.template.metadata.labels.app", defkit.VelaCtx().Name()).
				Set("spec.template.spec.containers[0].name", defkit.VelaCtx().Name()).
				Set("spec.template.spec.containers[0].image", image))
		})
}
`
