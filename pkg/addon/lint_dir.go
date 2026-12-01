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

package addon

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/defkitcrate"
)

// LintAddonDir lints the addon in dir, as packaging and pushing it do: a
// warning is written to out, and any error finding refuses the addon. An
// inline DefKit crate is compiled on this machine. The modules its crate
// lines and module imports name are fetched through modules; nil fetches
// none, so an addon naming one is refused, naming it.
func LintAddonDir(ctx context.Context, dir string, out io.Writer, modules crate.ModuleFetcher) error {
	pkg, err := LoadLocalInstallPackage(filepath.Base(dir), dir)
	if err != nil {
		return fmt.Errorf("load the addon in %s: %w", dir, err)
	}
	if pkg.Name == "" {
		return fmt.Errorf("%s is not an addon: it has no %s naming one", dir, MetadataFileName)
	}
	if err := resolveAddonSources(ctx, pkg, modules); err != nil {
		return fmt.Errorf("addon %s: %w", pkg.Name, err)
	}
	findings, err := LintAddon(ctx, pkg)
	if err != nil {
		return err
	}
	var errs []string
	for _, f := range findings {
		line := f.Path + ": " + f.Message
		if f.Severity == LintError {
			errs = append(errs, line)
			continue
		}
		_, _ = fmt.Fprintf(out, "warning: %s\n", line)
	}
	if len(errs) > 0 {
		return fmt.Errorf("addon %s fails its lint:\n  %s", pkg.Name, strings.Join(errs, "\n  "))
	}
	return nil
}

// resolveAddonSources compiles pkg's inline DefKit crates and fetches the
// modules its inline crates name, so its lint sees each line's definitions,
// and checks that the modules its module imports name can be fetched.
func resolveAddonSources(ctx context.Context, pkg *InstallPackage, modules crate.ModuleFetcher) error {
	for i, c := range pkg.InlineCrates {
		resolved, err := NewCrateResolver(ctx, modules, defkitcrate.Local())(c)
		if err != nil {
			return err
		}
		pkg.InlineCrates[i] = resolved
	}
	for _, imp := range pkg.Imports {
		if imp.Enabled && imp.Modules != nil {
			if _, err := crate.ResolveSources(ctx, imp.ModuleCrate(pkg.Version), modules); err != nil {
				return err
			}
		}
	}
	return nil
}
