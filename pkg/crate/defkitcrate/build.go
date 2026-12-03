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

// Package defkitcrate compiles the Go lines of a DefKit crate to CUE
// definitions, with the go toolchain of the machine it runs on. Only the vela
// CLI calls it (vela crate publish, vela def test, vela addon package, push
// and a local enable): vela-core never builds Go.
package defkitcrate

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/definition/goloader"
)

// Compile extracts a DefKit crate's source archive and compiles each line
// directory holding Go, returning each definition keyed by its path,
// <line>/definitions/<name>.cue. A definition that fails to compile fails
// it, naming the line and the Go file.
func Compile(ctx context.Context, archive []byte) (map[string][]byte, error) {
	dir, err := os.MkdirTemp("", "vela-defkit-crate-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	src := filepath.Join(dir, "crate")
	if err := crate.ExtractDefKitSource(archive, src); err != nil {
		return nil, err
	}
	return CompileDir(ctx, src)
}

// CompileDir compiles each line directory of the DefKit crate in src that
// holds Go, as Compile does.
func CompileDir(ctx context.Context, src string) (map[string][]byte, error) {
	if _, err := os.Stat(filepath.Join(src, "go.mod")); err != nil {
		return nil, fmt.Errorf("a DefKit crate needs a go.mod at its root: %w", err)
	}
	lines, err := lineDirs(src)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, line := range lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := compileLine(src, line, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// lineDirs are the v<N> directories at the crate root, as the crate parser
// reads lines, that hold defkit Go.
func lineDirs(src string) ([]string, error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "v") {
			continue
		}
		files, err := goloader.DiscoverDefinitions(filepath.Join(src, e.Name()))
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			lines = append(lines, e.Name())
		}
	}
	sort.Strings(lines)
	return lines, nil
}

// compileLine compiles the Go package of line in the crate at src into out,
// with the loader vela def gen-module uses.
func compileLine(src, line string, out map[string][]byte) error {
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	results, err := goloader.LoadFromDirectoryOptimized(filepath.Join(absSrc, line))
	if err != nil {
		return fmt.Errorf("line %s: %w", line, err)
	}
	var failed []string
	for _, r := range results {
		file := relSlash(absSrc, r.Definition.FilePath)
		switch {
		case r.Error != nil:
			failed = append(failed, fmt.Sprintf("%s: %v", file, r.Error))
		case strings.TrimSpace(r.CUE) == "":
			failed = append(failed, fmt.Sprintf("%s: %s produced no CUE", file, r.Definition.FunctionName))
		default:
			p := path.Join(line, "definitions", r.Definition.Name+".cue")
			if _, ok := out[p]; ok {
				failed = append(failed, fmt.Sprintf("%s: %s %s is declared twice", file, r.Definition.Type, r.Definition.Name))
				continue
			}
			out[p] = []byte(r.CUE)
		}
	}
	if len(failed) > 0 {
		sort.Strings(failed)
		return fmt.Errorf("line %s: %d definitions failed to compile:\n  %s", line, len(failed), strings.Join(failed, "\n  "))
	}
	return nil
}

// relSlash is p relative to dir with forward slashes, or p when it is not
// under dir.
func relSlash(dir, p string) string {
	rel, err := filepath.Rel(dir, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		return p
	}
	return filepath.ToSlash(rel)
}

var (
	localMu sync.Mutex
	// local holds what a crate compiled to by its source digest, so a
	// process compiles each crate once.
	local = map[string]map[string][]byte{}
)

// Local compiles a DefKit crate on this machine, once per source digest.
func Local() crate.DefKitCompiler {
	return func(ctx context.Context, c *crate.Crate) (map[string][]byte, error) {
		localMu.Lock()
		files, ok := local[c.DefKit.Digest]
		localMu.Unlock()
		if ok {
			return files, nil
		}
		files, err := Compile(ctx, c.DefKit.Archive)
		if err != nil {
			return nil, err
		}
		localMu.Lock()
		local[c.DefKit.Digest] = files
		localMu.Unlock()
		return files, nil
	}
}

// BuildTemp compiles the DefKit crate at src into a temporary copy, an
// ordinary CUE crate, and returns the copy's path, the definition files it
// wrote and a function removing it. A CUE crate is not copied: the path is
// src and the function does nothing.
func BuildTemp(ctx context.Context, src string) (string, []string, func(), error) {
	h, err := crate.ReadHeader(os.DirFS(src))
	if err != nil {
		return "", nil, nil, fmt.Errorf("crate %s: %w", src, err)
	}
	if h.Type != crate.TypeDefKit {
		return src, nil, func() {}, nil
	}
	tmp, err := os.MkdirTemp("", "vela-defkit-crate-")
	if err != nil {
		return "", nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	dst := filepath.Join(tmp, filepath.Base(filepath.Clean(src)))
	written, err := Build(ctx, src, dst)
	if err != nil {
		cleanup()
		return "", nil, nil, err
	}
	return dst, written, cleanup, nil
}

// Build copies the DefKit crate at src to dst with each Go line compiled to
// v<N>/definitions/<name>.cue and the Go removed, leaving an ordinary CUE
// crate whose _crate.cue still records type defkit. The Go builds in src,
// where its go.mod and any relative replace in it resolve. It returns the
// definition files written, relative to dst.
func Build(ctx context.Context, src, dst string) ([]string, error) {
	parsed, err := crate.ParseCrateDir(src)
	if err != nil {
		return nil, err
	}
	files, err := CompileDir(ctx, src)
	if err != nil {
		return nil, fmt.Errorf("crate %s: %w", parsed.Name, err)
	}
	// Resolving checks what compiled as an install would: each file renders
	// one definition, no name is defined twice in a line, no Go line is empty.
	if _, err := crate.ResolveDefKit(ctx, parsed, func(context.Context, *crate.Crate) (map[string][]byte, error) {
		return files, nil
	}); err != nil {
		return nil, err
	}
	if err := copyTree(src, dst); err != nil {
		return nil, fmt.Errorf("crate %s: %w", parsed.Name, err)
	}
	written := make([]string, 0, len(files))
	for p := range files {
		written = append(written, p)
	}
	sort.Strings(written)
	for _, p := range written {
		target := filepath.Join(dst, filepath.FromSlash(p))
		if _, err := os.Stat(target); err == nil {
			return nil, fmt.Errorf("crate %s: its Go compiles to %s, which already exists", parsed.Name, p)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return nil, err
		}
		if err := os.WriteFile(target, files[p], 0o600); err != nil {
			return nil, err
		}
	}
	if err := removeGo(dst); err != nil {
		return nil, fmt.Errorf("crate %s: %w", parsed.Name, err)
	}
	return written, nil
}

// copyTree copies the tree at src into dst, leaving out .git. It refuses a
// symlink rather than follow it out of the tree.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir() && d.Name() == ".git":
			return filepath.SkipDir
		case d.IsDir():
			return os.MkdirAll(target, 0o750)
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file", rel)
		}
		data, err := os.ReadFile(filepath.Clean(p))
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}

// isGoFile reports whether name is Go source or module state.
func isGoFile(name string) bool {
	switch name {
	case "go.mod", "go.sum", "go.work", "go.work.sum":
		return true
	}
	return strings.HasSuffix(name, ".go")
}

// removeGo removes the Go sources under dir and the folders left empty.
func removeGo(dir string) error {
	var dirs []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != dir {
				dirs = append(dirs, p)
			}
			return nil
		}
		if isGoFile(d.Name()) {
			return os.Remove(p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Deepest first, so a parent left empty by its children goes too.
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			if err := os.Remove(d); err != nil {
				return err
			}
		}
	}
	return nil
}
