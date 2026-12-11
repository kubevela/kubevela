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

package sources

import (
	"fmt"
	"sync"

	"cuelang.org/go/cue/build"
	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/cue/util"
	"github.com/kubevela/pkg/util/maps"
)

// A cuex compiler hands every compile the same import instances, parsed once per package, and
// CUE writes into an instance as it resolves it (the import's unresolved identifiers). Two
// compiles at once on one compiler therefore race, which the race detector reports for every
// prefetch: its workers compile their bindings' templates concurrently. Each writer stores the
// same value, so nothing has gone wrong in practice, but nothing guarantees a later CUE keeps
// that up.
//
// Serializing the compiles would serialize the fetches too, since a template's provider calls
// run inside its compile. So each prefetch worker compiles with a compiler of its own instead:
// the same packages and providers, with import instances parsed for it. Parsing them costs
// several times a build, so the compilers are kept in a pool and reused by later prefetches,
// one worker at a time, for as long as the source compiler's packages are the same.

// prefetchCompilers is the process's pool, a variable so tests can replace it.
var prefetchCompilers = &compilerPool{}

// maxPrefetchCompilerLeases is how many compilers the process's prefetch workers may hold at
// once, built or being built, across every render. Each render runs up to prefetchConcurrency
// workers, and renders run concurrently, so without it every render in flight could build that
// many compilers of its own. Two renders' worth keeps two renders prefetching at full width.
const maxPrefetchCompilerLeases = 2 * prefetchConcurrency

// compilerPool keeps idle compilers built from one compiler's packages.
type compilerPool struct {
	mu sync.Mutex
	// base and pkgs are the compiler and its packages the idle compilers were built from.
	base *upstreamcuex.Compiler
	pkgs []cuexruntime.Package
	idle []*upstreamcuex.Compiler
	// leased counts the compilers given out and not yet given back, being built included.
	leased int
	// maxLeases bounds leased; 0 is maxPrefetchCompilerLeases. Tests lower it.
	maxLeases int
	// built counts the compilers built, for tests.
	built int
}

// get returns a compiler for one worker's use, like c, and the function that gives it back. A
// compiler that is not a cuex compiler (one a caller or a test supplied) cannot be rebuilt, and
// is used as given. When the process's workers already hold maxPrefetchCompilerLeases, get
// returns ok false and the worker leaves its binding to the lazy path, which resolves it with
// the source compiler. Waiting instead would let one render's slow sources hold up every other
// render's prefetch.
func (p *compilerPool) get(c SourceCompiler) (compiler SourceCompiler, giveBack func(), ok bool) {
	base, isCuex := c.(*upstreamcuex.Compiler)
	if !isCuex || base == nil || base.PackageManager == nil {
		return c, func() {}, true
	}
	pkgs := base.GetPackages()
	p.mu.Lock()
	maxLeases := p.maxLeases
	if maxLeases <= 0 {
		maxLeases = maxPrefetchCompilerLeases
	}
	if p.leased >= maxLeases {
		p.mu.Unlock()
		return nil, nil, false
	}
	p.leased++
	if p.base != base || !samePackages(p.pkgs, pkgs) {
		p.base, p.pkgs, p.idle = base, pkgs, nil
	}
	if n := len(p.idle); n > 0 {
		own := p.idle[n-1]
		p.idle = p.idle[:n-1]
		p.mu.Unlock()
		return own, func() { p.put(base, pkgs, own) }, true
	}
	p.mu.Unlock()
	own, err := withOwnImports(base.PackageManager)
	if err != nil {
		// A package that parsed once parses again, so this does not happen; if it did, the
		// worker compiles with the shared compiler, as before.
		p.mu.Lock()
		p.leased--
		p.mu.Unlock()
		return c, func() {}, true
	}
	p.mu.Lock()
	p.built++
	p.mu.Unlock()
	return own, func() { p.put(base, pkgs, own) }, true
}

// put gives back a compiler built from base's pkgs, kept while they are still the pool's and
// it holds fewer than a prefetch uses at once.
func (p *compilerPool) put(base *upstreamcuex.Compiler, pkgs []cuexruntime.Package, own *upstreamcuex.Compiler) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leased--
	if p.base != base || !samePackages(p.pkgs, pkgs) || len(p.idle) >= prefetchConcurrency {
		return
	}
	p.idle = append(p.idle, own)
}

// samePackages reports whether a and b hold the same packages, in any order.
func samePackages(a, b []cuexruntime.Package) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[cuexruntime.Package]int, len(a))
	for _, pkg := range a {
		seen[pkg]++
	}
	for _, pkg := range b {
		if seen[pkg] == 0 {
			return false
		}
		seen[pkg]--
	}
	return true
}

// withOwnImports builds a compiler of m's packages whose import instances are its own. Each
// package keeps the key and the side (internal or external) it has in m: an external package
// (a Package object the compiler loaded from the cluster) stays external, and one at the same
// path as an internal package does not replace it.
func withOwnImports(m *cuexruntime.PackageManager) (*upstreamcuex.Compiler, error) {
	own := cuexruntime.NewPackageManager()
	for _, side := range []struct {
		from, to *maps.SyncMap[string, cuexruntime.Package]
	}{
		{m.Internals, own.Internals},
		{m.Externals, own.Externals},
	} {
		for key, pkg := range side.from.Data() {
			copied, err := withOwnImport(pkg)
			if err != nil {
				return nil, err
			}
			side.to.Set(key, copied)
		}
	}
	return &upstreamcuex.Compiler{PackageManager: own}, nil
}

// withOwnImport returns pkg with its import instance parsed again from its templates.
func withOwnImport(pkg cuexruntime.Package) (cuexruntime.Package, error) {
	templates := pkg.GetTemplates()
	files := make(map[string]string, len(templates))
	for i, tmpl := range templates {
		name := "-"
		if len(templates) > 1 {
			name = fmt.Sprintf("%d.cue", i)
		}
		files[name] = tmpl
	}
	imp, err := util.BuildImport(pkg.GetPath(), files)
	if err != nil {
		return nil, fmt.Errorf("package %s: %w", pkg.GetPath(), err)
	}
	return ownImports{Package: pkg, imports: []*build.Instance{imp}}, nil
}

// ownImports is a package with import instances of its own; everything else is the package's.
type ownImports struct {
	cuexruntime.Package
	imports []*build.Instance
}

// GetImports returns the package's own instances.
func (o ownImports) GetImports() []*build.Instance { return o.imports }
