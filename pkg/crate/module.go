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

package crate

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/utils"
)

const (
	// ModuleFileName is the metadata file at the root of a published module.
	ModuleFileName = "module.yaml"
	// ModuleDefinitionsDir holds a published module's definitions, at any depth.
	ModuleDefinitionsDir = "definitions"

	// AnnotationModule is the OCI annotation naming a published module.
	AnnotationModule = "crates.oam.dev/module"
	// AnnotationModuleDefinitions lists a published module's definitions as
	// <Kind>/<name>, comma-separated and sorted.
	AnnotationModuleDefinitions = "crates.oam.dev/definitions"
)

// Module is a published definition module: the definitions a line that names
// it as its source installs as its own.
type Module struct {
	Name    string
	Version string
	// Revision is the registry revision the module was read at, empty when
	// the registry cannot report one.
	Revision string
	// Definitions are the module's rendered definitions, in path order.
	Definitions []map[string]interface{}
}

// ModuleFetcher fetches the module a source names.
type ModuleFetcher func(ctx context.Context, src Source) (*Module, error)

// ParseModule reads a published module from fsys, rooted at the module: its
// module.yaml, which must name the module name, and every definition file
// under definitions/ at any depth. version is the tag it was published under.
func ParseModule(fsys fs.FS, name, version string) (*Module, error) {
	data, err := fs.ReadFile(fsys, ModuleFileName)
	if err != nil {
		return nil, fmt.Errorf("module %s: read %s: %w", name, ModuleFileName, err)
	}
	var meta struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := yaml.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("module %s: %s: %w", name, ModuleFileName, err)
	}
	if meta.Metadata.Name != name {
		return nil, fmt.Errorf("%s names module %q, not %q", ModuleFileName, meta.Metadata.Name, name)
	}

	files, err := definitionFiles(fsys, ModuleDefinitionsDir)
	if err != nil {
		return nil, fmt.Errorf("module %s: read %s: %w", name, ModuleDefinitionsDir, err)
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("module %s has no definitions", name)
	}
	m := &Module{Name: name, Version: version}
	var warnings []string
	from := map[string]string{}
	for _, p := range files {
		def, err := readDefinitionFile(fsys, p, &warnings)
		if err != nil {
			return nil, fmt.Errorf("module %s: %w", name, err)
		}
		key := definitionKey(def)
		if first, ok := from[key]; ok {
			return nil, fmt.Errorf("module %s: %s is defined twice: in %s and %s", name, key, first, p)
		}
		from[key] = p
		m.Definitions = append(m.Definitions, def)
	}
	return m, nil
}

// definitionFiles lists the files under dir at any depth, test files left
// out. It reads with fs.ReadDir alone, which every crate fs.FS serves.
func definitionFiles(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		if e.IsDir() {
			nested, err := definitionFiles(fsys, p)
			if err != nil {
				return nil, err
			}
			files = append(files, nested...)
		} else if !utils.IsCUETestFile(p) {
			files = append(files, p)
		}
	}
	return files, nil
}

// definitionKey is a definition as <Kind> <name>, which is what must be
// unique among the definitions one line installs.
func definitionKey(def map[string]interface{}) string {
	kind, _ := def["kind"].(string)
	return kind + " " + memberName(def)
}

// ModuleArtifact is a module packaged for publication.
type ModuleArtifact struct {
	Module      *Module
	Tag         string
	Annotations map[string]string
	Archive     []byte
}

// PackageModule packages definitions, keyed by their slash-separated path
// under definitions/, as a Helm chart named name and tagged version, with
// moduleYAML as its module.yaml under name. A nil moduleYAML writes a minimal
// one. The package is parsed back before it is returned, so what publishes is
// what a render reads.
func PackageModule(name, version string, moduleYAML []byte, definitions map[string][]byte) (*ModuleArtifact, error) {
	if err := ValidateSource(Source{Name: name, Version: version}, "the module"); err != nil {
		return nil, err
	}
	if err := validateCrateVersion(version, "the module"); err != nil {
		return nil, fmt.Errorf("%w; a module is published at an exact version", err)
	}
	meta, err := moduleMetadata(name, moduleYAML)
	if err != nil {
		return nil, err
	}

	workdir, err := os.MkdirTemp("", "vela-module-publish-")
	if err != nil {
		return nil, fmt.Errorf("package module %q: create work directory: %w", name, err)
	}
	defer func() {
		_ = os.RemoveAll(workdir)
	}()
	treeDir := filepath.Join(workdir, "tree")
	if err := os.MkdirAll(filepath.Join(treeDir, ModuleDefinitionsDir), 0o750); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(treeDir, ModuleFileName), meta, 0o600); err != nil {
		return nil, err
	}
	for rel, data := range definitions {
		clean := path.Clean(rel)
		if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return nil, fmt.Errorf("package module %q: definition path %s is outside definitions/", name, rel)
		}
		if utils.IsCUETestFile(clean) {
			continue
		}
		p := filepath.Join(treeDir, ModuleDefinitionsDir, filepath.FromSlash(clean))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return nil, err
		}
	}

	parsed, err := ParseModule(os.DirFS(treeDir), name, version)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(parsed.Definitions))
	for _, d := range parsed.Definitions {
		kind, _ := d["kind"].(string)
		keys = append(keys, kind+"/"+memberName(d))
	}
	sort.Strings(keys)
	annotations := map[string]string{AnnotationModule: name, AnnotationModuleDefinitions: strings.Join(keys, ",")}

	archive, err := packageChart(workdir, treeDir, &chart.Metadata{
		APIVersion:  chart.APIVersionV2,
		Name:        name,
		Version:     version,
		AppVersion:  version,
		Type:        chartTypeLibrary,
		Description: fmt.Sprintf("KubeVela definition module %s", name),
		Annotations: annotations,
	})
	if err != nil {
		return nil, fmt.Errorf("package module %q: %w", name, err)
	}
	return &ModuleArtifact{Module: parsed, Tag: version, Annotations: annotations, Archive: archive}, nil
}

// moduleMetadata is moduleYAML with metadata.name set to name, or a minimal
// DefinitionModule when moduleYAML is empty.
func moduleMetadata(name string, moduleYAML []byte) ([]byte, error) {
	doc := map[string]interface{}{}
	if len(moduleYAML) > 0 {
		if err := yaml.Unmarshal(moduleYAML, &doc); err != nil {
			return nil, fmt.Errorf("package module %q: %s: %w", name, ModuleFileName, err)
		}
	}
	if doc["apiVersion"] == nil {
		doc["apiVersion"] = "core.oam.dev/v1beta1"
	}
	if doc["kind"] == nil {
		doc["kind"] = "DefinitionModule"
	}
	meta, _ := doc["metadata"].(map[string]interface{})
	if meta == nil {
		meta = map[string]interface{}{}
		doc["metadata"] = meta
	}
	meta["name"] = name
	return yaml.Marshal(doc)
}

// ResolveSources returns a copy of parsed with the definitions of each line's
// source module appended to the line's own, each source carrying the exact
// version and the revision it was read at, and the range it was resolved
// from. Only a line that can install is fetched: one switched off
// by a literal enabled: false, or in a crate switched off, never installs.
// A failed fetch fails, so a render never installs a line without its module,
// and a definition the line and its module both define is refused. parsed is
// returned as it is when no line names a source.
func ResolveSources(ctx context.Context, parsed *Crate, fetch ModuleFetcher) (*Crate, error) {
	sourced := false
	for _, l := range parsed.Lines {
		sourced = sourced || l.Source != nil
	}
	if !sourced {
		return parsed, nil
	}
	c := *parsed
	c.Lines = make(map[string]Line, len(parsed.Lines))
	for k, v := range parsed.Lines {
		c.Lines[k] = v
	}
	for _, v := range sortedLineNames(&c) {
		line := c.Lines[v]
		if line.Source == nil || c.Disabled || !line.Enabled {
			continue
		}
		src := *line.Source
		ref := src.Name + "@" + src.Version
		if fetch == nil {
			return nil, fmt.Errorf("crate %s line %s installs module %s, which needs a registry to fetch it from", c.Name, v, ref)
		}
		m, err := fetch(ctx, src)
		if err != nil {
			return nil, fmt.Errorf("crate %s line %s: fetch module %s: %w", c.Name, v, ref, err)
		}
		from := map[string]bool{}
		for _, d := range line.Definitions {
			from[definitionKey(d)] = true
		}
		defs := append(make([]map[string]interface{}, 0, len(line.Definitions)+len(m.Definitions)), line.Definitions...)
		for _, d := range m.Definitions {
			if key := definitionKey(d); from[key] {
				return nil, fmt.Errorf("crate %s line %s: %s is defined twice: in the line's definitions/ and in module %s", c.Name, v, key, ref)
			}
			defs = append(defs, d)
		}
		if naming.IsVersionRange(src.Version) {
			src.Range = src.Version
		}
		src.Version = m.Version
		src.Revision = m.Revision
		line.Source = &src
		line.Definitions = defs
		c.Lines[v] = line
	}
	return &c, nil
}
