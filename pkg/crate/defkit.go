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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oam-dev/kubevela/pkg/utils"
)

const (
	// TypeCUE is a crate whose lines ship CUE or YAML definition files.
	TypeCUE = "cue"
	// TypeDefKit is a crate whose root is a Go module and whose lines are
	// defkit packages. The vela CLI compiles each line to CUE before the crate
	// is published or its addon packaged; vela-core never builds Go.
	TypeDefKit = "defkit"
)

// MaxDefKitSourceSize caps the uncompressed size of a DefKit crate's source.
const MaxDefKitSourceSize = 64 << 20

// Header is what _crate.cue says about a crate before its lines are read.
type Header struct {
	// Name is the crate identity.
	Name string
	// Type is TypeCUE or TypeDefKit.
	Type string
}

// ReadHeader reads the crate name and type from _crate.cue in fsys.
func ReadHeader(fsys fs.FS) (Header, error) {
	name, err := readCUEStringField(fsys, "_crate.cue", "crate")
	if err != nil {
		return Header{}, fmt.Errorf("read crate name: %w", err)
	}
	typ, err := readCrateType(fsys, "_crate.cue")
	if err != nil {
		return Header{}, err
	}
	return Header{Name: name, Type: typ}, nil
}

// readCrateType reads the optional type field of the control file at p.
// Absent means TypeCUE.
func readCrateType(fsys fs.FS, p string) (string, error) {
	field, exists, err := lookupCUEField(fsys, p, "type")
	if err != nil {
		return "", err
	}
	if !exists {
		return TypeCUE, nil
	}
	s, err := field.String()
	if err != nil {
		return "", fmt.Errorf("field type in %s is not a string", p)
	}
	if s != TypeCUE && s != TypeDefKit {
		return "", fmt.Errorf("field type in %s must be %q or %q, not %q", p, TypeCUE, TypeDefKit, s)
	}
	return s, nil
}

// holdsGo reports whether dir in fsys holds a Go file at any depth.
func holdsGo(fsys fs.FS, dir string) (bool, error) {
	files, err := treeFiles(fsys, dir)
	if err != nil {
		return false, err
	}
	for _, p := range files {
		if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			return true, nil
		}
	}
	return false, nil
}

// treeFiles lists the files under dir in fsys at any depth, leaving out .git
// and the tests vela def test runs from the source. It reads with fs.ReadDir
// alone, which every crate fs.FS serves.
func treeFiles(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		switch {
		case e.IsDir() && (e.Name() == ".git" || utils.IsCUETestPath(p, true)):
		case e.IsDir():
			nested, err := treeFiles(fsys, p)
			if err != nil {
				return nil, err
			}
			files = append(files, nested...)
		case !utils.IsCUETestPath(p, false):
			files = append(files, p)
		}
	}
	return files, nil
}

// DefKitSource is a DefKit crate's source tree, as compiling it reads it.
type DefKitSource struct {
	// Archive is the tree as a gzipped tar: regular files only, in path
	// order, with no times or owners, so the same tree is the same bytes.
	Archive []byte
	// Digest is the sha256 of Archive, what a compiled crate is cached by.
	Digest string
}

// readDefKitSource archives the crate tree in fsys, leaving out .git and the
// tests vela def test runs from the source.
func readDefKitSource(fsys fs.FS) (*DefKitSource, error) {
	files, err := treeFiles(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read DefKit source: %w", err)
	}
	sort.Strings(files)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	total := 0
	for _, p := range files {
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("read DefKit source: %w", err)
		}
		if total += len(data); total > MaxDefKitSourceSize {
			return nil, fmt.Errorf("DefKit source is over %d MiB", MaxDefKitSourceSize>>20)
		}
		if err := tw.WriteHeader(&tar.Header{Name: p, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(buf.Bytes())
	return &DefKitSource{Archive: buf.Bytes(), Digest: hex.EncodeToString(sum[:])}, nil
}

// ExtractDefKitSource writes the files of a DefKit source archive under dir.
// It refuses a path leaving dir, anything but a regular file, and a tree over
// MaxDefKitSourceSize.
func ExtractDefKitSource(archive []byte, dir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("read DefKit source: %w", err)
	}
	tr := tar.NewReader(gz)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read DefKit source: %w", err)
		}
		name := path.Clean(h.Name)
		if h.Typeflag != tar.TypeReg || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("read DefKit source: %s is not a file inside the crate", h.Name)
		}
		if total += h.Size; total > MaxDefKitSourceSize {
			return fmt.Errorf("read DefKit source: over %d MiB", MaxDefKitSourceSize>>20)
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(tr, h.Size))
		if err != nil {
			return fmt.Errorf("read DefKit source: %w", err)
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			return err
		}
	}
}

// DefKitCompiler compiles the Go lines of a DefKit crate. It returns each
// compiled definition file keyed by its path, <line>/definitions/<name>.cue.
type DefKitCompiler func(ctx context.Context, c *Crate) (map[string][]byte, error)

// ResolveDefKit returns a copy of parsed with each Go line's compiled
// definitions appended to its own definitions/ files. A crate that installs
// no Go line compiles nothing. A definition defined twice in one line is
// refused, and so is a Go line left with none. parsed is returned as it is
// for a CUE crate.
//
// With a nil compile, as in vela-core, nothing is compiled: a Go line
// installs the definitions/ the vela CLI compiled into it, and one with none
// is refused, naming the crate and line.
func ResolveDefKit(ctx context.Context, parsed *Crate, compile DefKitCompiler) (*Crate, error) {
	if parsed.Type != TypeDefKit || parsed.Disabled {
		return parsed, nil
	}
	var goLines []string
	for _, v := range sortedLineNames(parsed) {
		if l := parsed.Lines[v]; l.GoPackage != "" && (l.Enabled || l.Condition != nil) {
			goLines = append(goLines, v)
		}
	}
	if len(goLines) == 0 {
		return parsed, nil
	}
	if compile == nil {
		for _, v := range goLines {
			if len(parsed.Lines[v].Definitions) == 0 {
				return nil, fmt.Errorf("crate %s line %s is DefKit Go with no compiled definitions; "+
					"vela-core does not build Go, so publish the crate with vela crate publish, "+
					"or package its addon with vela addon package or vela addon push, which compile it to CUE", parsed.Name, v)
			}
		}
		return parsed, nil
	}
	if parsed.DefKit == nil {
		return nil, fmt.Errorf("crate %s is a DefKit crate with no source", parsed.Name)
	}
	files, err := compile(ctx, parsed)
	if err != nil {
		return nil, fmt.Errorf("crate %s: %w", parsed.Name, err)
	}
	c := *parsed
	c.Lines = make(map[string]Line, len(parsed.Lines))
	for _, v := range sortedLineNames(parsed) {
		line := parsed.Lines[v]
		if line.GoPackage != "" {
			if line, err = compiledLine(parsed.Name, v, line, files); err != nil {
				return nil, err
			}
		}
		c.Lines[v] = line
	}
	return &c, nil
}

// compiledLine is line with the files compiled from its Go package appended.
func compiledLine(crateName, v string, line Line, files map[string][]byte) (Line, error) {
	prefix := line.GoPackage + "/definitions/"
	var names []string
	for p := range files {
		if strings.HasPrefix(p, prefix) && !strings.Contains(strings.TrimPrefix(p, prefix), "/") {
			names = append(names, p)
		}
	}
	sort.Strings(names)
	from := map[string]bool{}
	for _, d := range line.Definitions {
		from[definitionKey(d)] = true
	}
	defs := append(make([]map[string]interface{}, 0, len(line.Definitions)+len(names)), line.Definitions...)
	var warnings []string
	for _, p := range names {
		def, err := checkDefinitionFile(p, files[p], &warnings)
		if err != nil {
			return Line{}, fmt.Errorf("crate %s line %s: compiled %w", crateName, v, err)
		}
		key := definitionKey(def)
		if from[key] {
			return Line{}, fmt.Errorf("crate %s line %s: %s is defined twice: in the line's definitions/ and in its Go package", crateName, v, key)
		}
		from[key] = true
		defs = append(defs, def)
	}
	if len(defs) == 0 {
		return Line{}, fmt.Errorf("crate %s line %s: its Go package compiles to no definitions", crateName, v)
	}
	line.Definitions = defs
	return line, nil
}
