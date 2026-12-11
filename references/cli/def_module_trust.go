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
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattn/go-isatty"
	"golang.org/x/mod/module"
	"golang.org/x/term"

	"github.com/oam-dev/kubevela/pkg/definition/goloader"
	"github.com/oam-dev/kubevela/pkg/utils/util"
)

const (
	// FlagTrustModule lets a module command build and run code from a remote
	// module that is not in TrustedModulesEnv.
	FlagTrustModule = "trust-module"
	// TrustedModulesEnv lists remote modules whose code module commands may
	// build and run without asking: comma-separated module path patterns, in
	// the syntax of GOPRIVATE (for example github.com/myorg/*,gitlab.example.com/platform).
	TrustedModulesEnv = "VELA_TRUSTED_MODULES"
)

const trustModuleFlagUsage = "Build and run code from this remote module without asking (see " + TrustedModulesEnv + " to trust module paths permanently)"

// moduleTrustStdinIsTerminal reports whether the consent prompt can be shown:
// stdin is a terminal, including the Cygwin/MSYS2 pseudo-terminals of Git Bash
// on Windows, which term.IsTerminal does not recognise.
var moduleTrustStdinIsTerminal = func(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd())) || isatty.IsCygwinTerminal(f.Fd()) //nolint:gosec // file descriptors fit in int
}

// confirmModuleCode tells the user that a module command is about to build and
// run Go code from moduleRef, and for a remote module requires consent first:
// the --trust-module flag (trusted), a match in VELA_TRUSTED_MODULES, or a
// "y" at the prompt when stdin is a terminal. Without consent it returns an
// error before anything is downloaded or built. Local modules (the user's own
// directories) need no consent, except a directory named like a remote module
// path (see looksLikeModulePath), which needs --trust-module or a ./ prefix.
func confirmModuleCode(streams util.IOStreams, moduleRef, version string, trusted bool) error {
	noticeModuleCodeRuns(streams, moduleRef, version)
	local := !goloader.IsRemoteModuleRef(moduleRef)
	shapedLocal := local && looksLikeModulePath(moduleRef)
	if trusted || (local && !shapedLocal) {
		return nil
	}
	if shapedLocal {
		return fmt.Errorf("%s is a local directory named like the remote module path: pass ./%s to use the local directory, "+
			"or --%s to run its code anyway", moduleRef, filepath.ToSlash(moduleRef), FlagTrustModule)
	}
	modPath := goloader.RemoteModulePath(moduleRef)
	if patterns := strings.ReplaceAll(os.Getenv(TrustedModulesEnv), " ", ""); patterns != "" && module.MatchPrefixPatterns(patterns, modPath) {
		return nil
	}
	ref := moduleRefWithVersion(moduleRef, version)
	if moduleTrustStdinIsTerminal(streams.In) {
		streams.Errorf("Run code from remote module %s on this machine? (y/N) ", ref)
		answer, _ := bufio.NewReader(streams.In).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a == "y" || a == "yes" {
			return nil
		}
		return fmt.Errorf("not running code from remote module %s", ref)
	}
	return fmt.Errorf("remote module %s is not trusted: this command builds and runs its code on this machine. "+
		"Inspect it first with `vela def list-module %s` (which runs nothing), then pass --%s, or add its path to %s "+
		"(comma-separated module path patterns as for GOPRIVATE, for example %s/*)",
		ref, ref, FlagTrustModule, TrustedModulesEnv, firstPathElems(modPath, 2))
}

// looksLikeModulePath reports whether ref, which LoadModule resolves to a
// local directory because it exists on disk, is written like a remote module
// path (no ./, ../ or absolute prefix, more than one element, and a first
// element with a dot, as in github.com/org/defs; a single directory such as
// my.defs stays local). Such a directory is easy to mistake for (or plant as)
// the remote module, so it does not count as the user's own module.
func looksLikeModulePath(ref string) bool {
	if filepath.IsAbs(ref) || ref == "." || ref == ".." {
		return false
	}
	for _, p := range []string{"./", "../", ".\\", "..\\"} {
		if strings.HasPrefix(ref, p) {
			return false
		}
	}
	first, rest, nested := strings.Cut(filepath.ToSlash(ref), "/")
	return nested && rest != "" && strings.Contains(first, ".")
}

// moduleRefWithVersion returns moduleRef with version (when set) replacing any
// @version suffix.
func moduleRefWithVersion(moduleRef, version string) string {
	if version == "" {
		return moduleRef
	}
	if i := strings.LastIndex(moduleRef, "@"); i > 0 {
		moduleRef = moduleRef[:i]
	}
	return moduleRef + "@" + version
}

// firstPathElems returns the first n slash-separated elements of path, for an
// example allowlist pattern (github.com/myorg).
func firstPathElems(path string, n int) string {
	parts := strings.SplitN(path, "/", n+1)
	if len(parts) > n {
		parts = parts[:n]
	}
	return strings.Join(parts, "/")
}
