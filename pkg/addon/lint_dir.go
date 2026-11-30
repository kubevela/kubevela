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
)

// LintAddonDir lints the addon in dir, as packaging and pushing it do: a
// warning is written to out, and any error finding refuses the addon.
func LintAddonDir(ctx context.Context, dir string, out io.Writer) error {
	pkg, err := LoadLocalInstallPackage(filepath.Base(dir), dir)
	if err != nil {
		return fmt.Errorf("load the addon in %s: %w", dir, err)
	}
	if pkg.Name == "" {
		return fmt.Errorf("%s is not an addon: it has no %s naming one", dir, MetadataFileName)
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
