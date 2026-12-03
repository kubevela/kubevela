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

package crate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/condition"
	"github.com/oam-dev/kubevela/pkg/definition"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// ParseCrate reads the crate source tree from fsys (rooted at the crate
// directory) and returns its parsed Crate. It reads fsys only; it dispatches
// nothing to a cluster and performs no identity or structural validation
// beyond what validate.go covers.
func ParseCrate(fsys fs.FS) (*Crate, error) {
	name, err := readCUEStringField(fsys, "_crate.cue", "crate")
	if err != nil {
		return nil, fmt.Errorf("parse crate: read crate name: %w", err)
	}
	if err := validateCrateName(name, "_crate.cue"); err != nil {
		return nil, fmt.Errorf("parse crate: %w", err)
	}

	version, err := readCUEStringField(fsys, "_crate.cue", "version")
	if err != nil {
		return nil, fmt.Errorf("parse crate: read version: %w", err)
	}
	if err := validateCrateVersion(version, "_crate.cue"); err != nil {
		return nil, fmt.Errorf("parse crate: %w", err)
	}

	place, fromPolicy, err := readCratePlacement(fsys, "_crate.cue")
	if err != nil {
		return nil, fmt.Errorf("parse crate: read placement: %w", err)
	}

	params, err := readParameterSchema(fsys, "_crate.cue")
	if err != nil {
		return nil, fmt.Errorf("parse crate: %w", err)
	}
	scope := conditionScope(params)
	crateEnabled, crateCond, err := readEnabled(fsys, "_crate.cue", scope)
	if err != nil {
		return nil, fmt.Errorf("parse crate: %w", err)
	}

	reqs, err := readRequirements(fsys, "_crate.cue")
	if err != nil {
		return nil, fmt.Errorf("parse crate: %w", err)
	}

	typ, err := readCrateType(fsys, "_crate.cue")
	if err != nil {
		return nil, fmt.Errorf("parse crate: %w", err)
	}

	tierKStatus, err := readTierKStatus(fsys, "_crate.cue")
	if err != nil {
		return nil, fmt.Errorf("parse crate: %w", err)
	}

	var warnings []string
	auxiliary, excluded, err := readAuxiliaryDir(fsys, "auxiliary", &warnings)
	if err != nil {
		return nil, fmt.Errorf("parse crate: read auxiliary: %w", err)
	}
	tierKStatus.Exclude = excluded

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("parse crate: read root: %w", err)
	}

	lines := map[string]Line{}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "v") {
			continue
		}
		goPackage := false
		if typ == TypeDefKit {
			if goPackage, err = holdsGo(fsys, entry.Name()); err != nil {
				return nil, fmt.Errorf("parse line %s: %w", entry.Name(), err)
			}
		}
		line, err := parseLine(fsys, entry.Name(), scope, &warnings, goPackage)
		if err != nil {
			return nil, fmt.Errorf("parse line %s: %w", entry.Name(), err)
		}
		if _, exists := lines[line.APIVersion]; exists {
			return nil, fmt.Errorf("parse crate: duplicate line %q (from directory %s)", line.APIVersion, entry.Name())
		}
		lines[line.APIVersion] = *line
	}

	if err := validateLines(lines); err != nil {
		return nil, fmt.Errorf("parse crate: %w", err)
	}

	var defkit *DefKitSource
	if typ == TypeDefKit {
		if defkit, err = readDefKitSource(fsys); err != nil {
			return nil, fmt.Errorf("parse crate: %w", err)
		}
	}

	return &Crate{
		Name: name, Version: version, Type: typ, DefKit: defkit, Placement: place, FromPolicy: fromPolicy, Warnings: warnings, Auxiliary: auxiliary, KStatus: tierKStatus, Lines: lines,
		Parameters: params, Condition: crateCond, Disabled: !crateEnabled, Requirements: reqs,
	}, nil
}

// ParseCrateDir reads a crate from a local directory. It is the
// filesystem-backed convenience over ParseCrate, preserving callers that
// have a directory path rather than an fs.FS.
func ParseCrateDir(dir string) (*Crate, error) {
	return ParseCrate(os.DirFS(dir))
}

// parseLine reads one v<N> line directory from fsys: its apiVersion,
// Composition, and every file under definitions/ in sorted filename order.
// A goPackage line is a defkit package whose definitions compile later, so
// it may ship no files of its own.
func parseLine(fsys fs.FS, dir string, scope condition.Scope, warnings *[]string, goPackage bool) (*Line, error) {
	versionPath := path.Join(dir, "_version.cue")
	apiVersion, err := readCUEStringField(fsys, versionPath, "apiVersion")
	if err != nil {
		return nil, fmt.Errorf("read apiVersion: %w", err)
	}
	if err := validateAPIVersion(apiVersion, versionPath); err != nil {
		return nil, err
	}

	enabled, cond, err := readEnabled(fsys, versionPath, scope)
	if err != nil {
		return nil, fmt.Errorf("read enabled: %w", err)
	}

	place, err := readPlacementDefault(fsys, versionPath)
	if err != nil {
		return nil, fmt.Errorf("read placement: %w", err)
	}

	reqs, err := readRequirements(fsys, versionPath)
	if err != nil {
		return nil, err
	}

	tierKStatus, err := readTierKStatus(fsys, versionPath)
	if err != nil {
		return nil, err
	}

	auxiliary, excluded, err := readAuxiliaryDir(fsys, path.Join(dir, "auxiliary"), warnings)
	if err != nil {
		return nil, fmt.Errorf("read auxiliary: %w", err)
	}
	tierKStatus.Exclude = excluded

	source, err := readSource(fsys, versionPath)
	if err != nil {
		return nil, err
	}

	// A line that names a module or compiles from Go may ship no files of
	// its own.
	defsDir := path.Join(dir, "definitions")
	entries, err := fs.ReadDir(fsys, defsDir)
	if err != nil && ((source == nil && !goPackage) || !errors.Is(err, fs.ErrNotExist)) {
		return nil, fmt.Errorf("read definitions dir: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if source == nil && !goPackage {
		if err := validateDefinitionsNotEmpty(names, defsDir); err != nil {
			return nil, err
		}
	}

	defs := make([]map[string]interface{}, 0, len(names))
	for _, name := range names {
		rendered, err := readDefinitionFile(fsys, path.Join(defsDir, name), warnings)
		if err != nil {
			return nil, err
		}
		defs = append(defs, rendered)
	}

	line := &Line{APIVersion: apiVersion, Enabled: enabled, Condition: cond, Placement: place, Requirements: reqs, Auxiliary: auxiliary, KStatus: tierKStatus, Definitions: defs, Source: source}
	if goPackage {
		line.GoPackage = dir
	}
	return line, nil
}

// readDefinitionFile reads and renders one definition file of a line or a
// module, checking what a crate stamps on it is not already set.
func readDefinitionFile(fsys fs.FS, defPath string, warnings *[]string) (map[string]interface{}, error) {
	name := path.Base(defPath)
	data, err := fs.ReadFile(fsys, defPath)
	if err != nil {
		return nil, fmt.Errorf("read definition %s: %w", name, err)
	}
	return checkDefinitionFile(defPath, data, warnings)
}

// checkDefinitionFile renders the definition file at defPath, holding data,
// checking what a crate stamps on it is not already set.
func checkDefinitionFile(defPath string, data []byte, warnings *[]string) (map[string]interface{}, error) {
	name := path.Base(defPath)
	rendered, err := renderDefinition(name, data)
	if err != nil {
		return nil, fmt.Errorf("render definition %s: %w", name, err)
	}
	if spec, _ := rendered["spec"].(map[string]interface{}); spec["crate"] != nil || spec["apiVersion"] != nil {
		return nil, fmt.Errorf("%s sets crate or apiVersion; a crate's definitions take both from _crate.cue and the line", defPath)
	}
	if err := validateDefinitionName(rendered, defPath); err != nil {
		return nil, err
	}
	if err := checkObjectPlacement(rendered, defPath); err != nil {
		return nil, err
	}
	// A runtime mark on a definition does not move it. Definitions stay on
	// the hub, so say so here. hub/ warns for the same mark because there
	// the annotation wins.
	if value, marked, _ := objectPlacementValue(rendered); marked && value == oam.PlacementRuntime {
		notePlacement(warnings, fmt.Sprintf("%s has placement annotation %q; a definition stays on the hub, so the annotation is ignored", defPath, value))
	}
	return rendered, nil
}

// readSource reads the optional source field of a line's _version.cue: the
// definition module the line installs, at an exact version.
func readSource(fsys fs.FS, p string) (*Source, error) {
	field, exists, err := lookupCUEField(fsys, p, "source")
	if err != nil || !exists {
		return nil, err
	}
	if field.Kind() != cue.StructKind {
		return nil, fmt.Errorf("source in %s must be {name, version, registry?}", p)
	}
	src := &Source{}
	iter, err := field.Fields()
	if err != nil {
		return nil, fmt.Errorf("source in %s: %w", p, err)
	}
	for iter.Next() {
		key := iter.Selector().String()
		var into *string
		switch key {
		case "name":
			into = &src.Name
		case "version":
			into = &src.Version
		case "registry":
			into = &src.Registry
		default:
			if slices.Contains(naming.AddressFields, key) {
				return nil, naming.AddressFieldError("source."+key, p)
			}
			return nil, fmt.Errorf("source in %s: unknown field %q; a source is {name, version, registry?}", p, key)
		}
		if *into, err = iter.Value().String(); err != nil {
			return nil, fmt.Errorf("source.%s in %s must be a string", key, p)
		}
	}
	if err := naming.CheckRegistryRef(src.Registry, p); err != nil {
		return nil, err
	}
	if err := ValidateSource(*src, p); err != nil {
		return nil, err
	}
	return src, nil
}

// renderDefinition compiles a single definition file into its unstructured
// object: .cue through KubeVela's own definition renderer, .yaml/.yml by
// unmarshaling; any other extension is rejected.
func renderDefinition(name string, data []byte) (map[string]interface{}, error) {
	switch {
	case strings.HasSuffix(name, ".cue"):
		def := &definition.Definition{}
		if err := def.FromCUEString(string(data), nil); err != nil {
			return nil, err
		}
		return def.Object, nil
	case strings.HasSuffix(name, ".yaml"), strings.HasSuffix(name, ".yml"):
		return unmarshalYAML(data)
	default:
		return nil, fmt.Errorf("unsupported definition file type: %s", name)
	}
}

// readAuxiliaryDir reads every file directly under dir, then every file
// directly under dir/hub. A file in hub/ with no placement annotation is
// stamped resource.oam.dev/placement: hub, so the folder beats the crate
// and line defaults. An annotation already on the object wins, and a
// runtime annotation there is a warning. hub/ is not recursed. Any other
// subdirectory is skipped with a warning. A missing dir is not an error:
// it means "no auxiliary objects". The objects marked +kstatus=exclude are
// returned beside them.
func readAuxiliaryDir(fsys fs.FS, dir string, warnings *[]string) ([]map[string]interface{}, []ObjectRef, error) {
	objects, excluded, err := readAuxiliaryFiles(fsys, dir, false, warnings)
	if err != nil {
		return nil, nil, err
	}
	if err := warnOtherAuxiliaryDirs(fsys, dir, warnings); err != nil {
		return nil, nil, err
	}
	hubDir := path.Join(dir, "hub")
	if err := warnNestedHubDirs(fsys, hubDir, warnings); err != nil {
		return nil, nil, err
	}
	hubObjects, hubExcluded, err := readAuxiliaryFiles(fsys, hubDir, true, warnings)
	if err != nil {
		return nil, nil, err
	}
	return append(objects, hubObjects...), append(excluded, hubExcluded...), nil
}

// readAuxiliaryFiles reads the files directly in dir, in filename order.
// Subdirectories are skipped. A missing dir returns no objects. When hubFolder
// is set, an object with no placement annotation is stamped hub. The objects
// marked +kstatus=exclude are returned beside them.
func readAuxiliaryFiles(fsys fs.FS, dir string, hubFolder bool, warnings *[]string) ([]map[string]interface{}, []ObjectRef, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	var objects []map[string]interface{}
	var excluded []ObjectRef
	for _, name := range names {
		p := path.Join(dir, name)
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", p, err)
		}
		decoded, err := decodeAuxiliaryFile(name, data)
		if err != nil {
			return nil, nil, fmt.Errorf("decode %s: %w", p, err)
		}
		marked, err := markedObjects(name, data, decoded)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p, err)
		}
		excluded = append(excluded, marked...)
		for _, obj := range decoded {
			if err := checkObjectPlacement(obj, p); err != nil {
				return nil, nil, err
			}
			if !hubFolder {
				continue
			}
			if err := applyHubFolder(obj, p, warnings); err != nil {
				return nil, nil, err
			}
		}
		objects = append(objects, decoded...)
	}
	return objects, excluded, nil
}

// warnOtherAuxiliaryDirs records subdirectories other than hub/. Those files
// are not installed. A missing dir is not an error.
func warnOtherAuxiliaryDirs(fsys fs.FS, dir string, warnings *[]string) error {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	names := dirNamesOtherThanHub(entries)
	for _, name := range names {
		notePlacement(warnings, fmt.Sprintf("%s is not a recognized folder and is ignored; only hub/ is recognized under auxiliary/", path.Join(dir, name)))
	}
	return nil
}

// warnNestedHubDirs records subdirectories of hub/. Those files are not
// installed, because hub/ is not recursed. A missing hub/ is not an error.
func warnNestedHubDirs(fsys fs.FS, hubDir string, warnings *[]string) error {
	entries, err := fs.ReadDir(fsys, hubDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		notePlacement(warnings, fmt.Sprintf("%s is not read; hub/ does not recurse into sub-folders", path.Join(hubDir, name)))
	}
	return nil
}

func dirNamesOtherThanHub(entries []fs.DirEntry) []string {
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "hub" {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}

func notePlacement(warnings *[]string, msg string) {
	*warnings = append(*warnings, msg)
}

// checkObjectPlacement rejects a placement annotation that is not hub or
// runtime, naming the file. An object with no annotation is valid. A marker
// on a definition is checked the same way and then ignored: definitions
// install on the hub either way. The caller warns when that marker is runtime.
func checkObjectPlacement(obj map[string]interface{}, filePath string) error {
	_, _, err := objectPlacementValue(obj)
	if err != nil {
		return fmt.Errorf("%s: %w", filePath, err)
	}
	return nil
}

// applyHubFolder stamps hub on an object that has no placement annotation.
// An annotation already on the object wins. runtime inside hub/ is a warning.
func applyHubFolder(obj map[string]interface{}, filePath string, warnings *[]string) error {
	value, ok, err := objectPlacementValue(obj)
	if err != nil {
		return fmt.Errorf("%s: %w", filePath, err)
	}
	if !ok {
		if err := stampHub(obj); err != nil {
			return fmt.Errorf("stamp %s: %w", filePath, err)
		}
		return nil
	}
	if value == oam.PlacementRuntime {
		notePlacement(warnings, fmt.Sprintf("%s is in hub/ but its own placement annotation is %q; the annotation wins, so it is not hub-only", filePath, value))
	}
	return nil
}

func objectPlacementValue(obj map[string]interface{}) (string, bool, error) {
	meta, _ := obj["metadata"].(map[string]interface{})
	if meta == nil {
		return "", false, nil
	}
	rawAnns, exists := meta["annotations"]
	if !exists || rawAnns == nil {
		return "", false, nil
	}
	anns, ok := rawAnns.(map[string]interface{})
	if !ok {
		return "", false, fmt.Errorf("metadata.annotations is not an object")
	}
	raw, exists := anns[oam.AnnotationPlacement]
	if !exists || raw == nil {
		return "", false, nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", false, fmt.Errorf("annotation %s must be a string", oam.AnnotationPlacement)
	}
	if err := oam.ValidatePlacement(value); err != nil {
		return "", false, err
	}
	return value, true, nil
}

// stampHub sets resource.oam.dev/placement to hub. The caller has already
// checked that the object has no placement annotation of its own.
func stampHub(obj map[string]interface{}) error {
	raw, ok := obj["metadata"]
	if !ok || raw == nil {
		raw = map[string]interface{}{}
		obj["metadata"] = raw
	}
	meta, ok := raw.(map[string]interface{})
	if !ok {
		return fmt.Errorf("metadata is not an object")
	}
	var anns map[string]interface{}
	if rawAnn, exists := meta["annotations"]; exists && rawAnn != nil {
		anns, ok = rawAnn.(map[string]interface{})
		if !ok {
			return fmt.Errorf("metadata.annotations is not an object")
		}
	} else {
		anns = map[string]interface{}{}
		meta["annotations"] = anns
	}
	anns[oam.AnnotationPlacement] = oam.PlacementHub
	return nil
}

// decodeAuxiliaryFile decodes one auxiliary file into the objects it
// contains: a .yaml/.yml file may hold multiple "---"-separated documents,
// each becoming its own object; a .cue file is a single object at its root.
// Any other extension is an error naming the file, not a silent skip.
func decodeAuxiliaryFile(name string, data []byte) ([]map[string]interface{}, error) {
	switch {
	case strings.HasSuffix(name, ".yaml"), strings.HasSuffix(name, ".yml"):
		return decodeYAMLDocuments(data)
	case strings.HasSuffix(name, ".cue"):
		obj, err := decodeCUEObject(data)
		if err != nil {
			return nil, err
		}
		return []map[string]interface{}{obj}, nil
	default:
		return nil, fmt.Errorf("unsupported auxiliary file type: %s", name)
	}
}

// decodeYAMLDocuments splits data on YAML document boundaries and unmarshals
// each into a generic map, skipping empty documents (a leading or trailing
// "---" produces one). This is what lets one auxiliary file hold several
// objects, the same way a plain Kubernetes manifest can.
func decodeYAMLDocuments(data []byte) ([]map[string]interface{}, error) {
	decoder := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), len(data))
	var docs []map[string]interface{}
	for {
		var raw map[string]interface{}
		if err := decoder.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		if len(raw) == 0 {
			continue
		}
		docs = append(docs, raw)
	}
	return docs, nil
}

// decodeCUEObject compiles a CUE auxiliary file and decodes its root value
// into a generic map. Unlike definitions/*.cue (which goes through
// definition.FromCUEString, the vela-definition wrapper), an auxiliary CUE
// file is a plain Kubernetes object at the top level: apiVersion, kind,
// metadata, and so on directly, not wrapped under a named key.
func decodeCUEObject(data []byte) (map[string]interface{}, error) {
	val := cuecontext.New().CompileBytes(data)
	if err := val.Err(); err != nil {
		return nil, err
	}
	var obj map[string]interface{}
	if err := val.Decode(&obj); err != nil {
		return nil, fmt.Errorf("decode cue value: %w", err)
	}
	return obj, nil
}

func unmarshalYAML(data []byte) (map[string]interface{}, error) {
	obj := map[string]interface{}{}
	if err := yaml.Unmarshal(data, &obj); err != nil {
		return nil, err
	}
	return obj, nil
}

// lookupCUEField returns the literal value of the top-level field fieldPath
// in the CUE file at p, and whether the file sets it. Only the field's own
// expression is compiled, so the rest of the file may import packages or read
// parameter and context; the identity fields themselves must be literals.
func lookupCUEField(fsys fs.FS, p, fieldPath string) (cue.Value, bool, error) {
	expr, err := topLevelField(fsys, p, fieldPath)
	if err != nil || expr == nil {
		return cue.Value{}, false, err
	}
	src, err := format.Node(expr)
	if err != nil {
		return cue.Value{}, false, fmt.Errorf("%s: %w", p, err)
	}
	val := cuecontext.New().CompileBytes(src)
	if err := val.Err(); err != nil || !val.IsConcrete() {
		return cue.Value{}, false, fmt.Errorf("field %s in %s must be a literal", fieldPath, p)
	}
	return val, true, nil
}

// topLevelField returns the value expression of the top-level field name in
// the CUE file at p, nil when the file does not set it.
func topLevelField(fsys fs.FS, p, name string) (ast.Expr, error) {
	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		return nil, err
	}
	f, err := parser.ParseFile(p, data)
	if err != nil {
		return nil, err
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.Field)
		if !ok {
			continue
		}
		if label, _, _ := ast.LabelName(fd.Label); label == name {
			return fd.Value, nil
		}
	}
	return nil, nil
}

// readCratePlacement reads _crate.cue's optional placement class and the
// topology policy its optional runtimeClusters field names for an inline
// crate.
func readCratePlacement(fsys fs.FS, p string) (string, string, error) {
	field, exists, err := lookupCUEField(fsys, p, "placement")
	if err != nil {
		return "", "", err
	}
	if exists && field.Kind() == cue.StructKind {
		return "", "", fmt.Errorf(`placement in %s is a class, "hub" or "runtime"; name a topology policy with runtimeClusters: fromPolicy`, p)
	}
	class, err := readPlacementDefault(fsys, p)
	if err != nil {
		return "", "", err
	}
	fromPolicy, err := readRuntimeClusters(fsys, p)
	return class, fromPolicy, err
}

// readRuntimeClusters reads the fromPolicy of _crate.cue's optional
// runtimeClusters field, the only key it takes there: clusters are the
// installer's to choose.
func readRuntimeClusters(fsys fs.FS, p string) (string, error) {
	field, exists, err := lookupCUEField(fsys, p, "runtimeClusters")
	if err != nil || !exists {
		return "", err
	}
	if field.Kind() != cue.StructKind {
		return "", fmt.Errorf("runtimeClusters in %s is not a struct", p)
	}
	fromPolicy := ""
	iter, err := field.Fields()
	if err != nil {
		return "", fmt.Errorf("%s: %w", p, err)
	}
	for iter.Next() {
		name := iter.Selector().Unquoted()
		if name != "fromPolicy" {
			return "", fmt.Errorf("runtimeClusters in %s takes fromPolicy only, not %q; the installer chooses clusters", p, name)
		}
		value, err := iter.Value().String()
		if err != nil {
			return "", fmt.Errorf("runtimeClusters.fromPolicy in %s is not a string", p)
		}
		if value == "" {
			return "", fmt.Errorf("runtimeClusters.fromPolicy in %s must name a topology policy", p)
		}
		fromPolicy = value
	}
	return fromPolicy, nil
}

// readPlacementDefault reads the optional placement field. A missing field
// means the file sets no default. A present value must be hub or runtime.
// An empty value is an error. Objects carry the same choice as the annotation
// resource.oam.dev/placement; this field is only the cue default.
func readPlacementDefault(fsys fs.FS, p string) (string, error) {
	const fieldName = "placement"
	field, exists, err := lookupCUEField(fsys, p, fieldName)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", nil
	}
	s, err := field.String()
	if err != nil {
		return "", fmt.Errorf("field %s in %s is not a string", fieldName, p)
	}
	if err := oam.ValidatePlacement(s); err != nil {
		return "", fmt.Errorf("%s: %w", p, err)
	}
	return s, nil
}

// readCUEStringField returns the string value at fieldPath (e.g. "crate",
// "version", "apiVersion"); a missing field is an error since these are
// required identity fields.
func readCUEStringField(fsys fs.FS, p, fieldPath string) (string, error) {
	field, exists, err := lookupCUEField(fsys, p, fieldPath)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", fmt.Errorf("field %s not found in %s", fieldPath, p)
	}
	return field.String()
}

// readEnabled reads the enabled field of the control file at p. A literal
// sets the result; an expression is parsed into a condition for Decide, with
// what it reads checked against scope. Absent means enabled.
func readEnabled(fsys fs.FS, p string, scope condition.Scope) (bool, *condition.File, error) {
	expr, err := topLevelField(fsys, p, "enabled")
	if err != nil {
		return false, nil, err
	}
	if expr == nil {
		return true, nil, nil
	}
	if lit, ok := expr.(*ast.Ident); ok && (lit.Name == "true" || lit.Name == "false") {
		return lit.Name == "true", nil, nil
	}
	if lit, ok := expr.(*ast.BasicLit); ok {
		if lit.Value == "true" || lit.Value == "false" {
			return lit.Value == "true", nil, nil
		}
		return false, nil, fmt.Errorf("enabled in %s must be a bool or a condition, found %s", p, lit.Value)
	}
	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		return false, nil, err
	}
	cond, err := condition.ParseFile(p, string(data), "enabled", scope)
	if err != nil {
		return false, nil, err
	}
	return true, cond, nil
}

// readParameterSchema compiles _crate.cue's parameter field, nil when the
// crate declares none.
func readParameterSchema(fsys fs.FS, p string) (*cue.Value, error) {
	expr, err := topLevelField(fsys, p, "parameter")
	if err != nil || expr == nil {
		return nil, err
	}
	src, err := format.Node(expr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	val := cuecontext.New().CompileBytes(src)
	if err := val.Err(); err != nil {
		return nil, fmt.Errorf("%s: parameter: %w", p, err)
	}
	return &val, nil
}
