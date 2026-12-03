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

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/crate"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
)

// CrateFetcher fetches a published crate from registry, or the default
// registry when it is empty, at version: exact, a range, or empty for the
// latest.
type CrateFetcher func(ctx context.Context, registry, name, version string) (*crate.Crate, error)

// RegistryCrateFetcher fetches crates through the crate registries, then the
// addon registries, cli reads.
func RegistryCrateFetcher(cli client.Client) CrateFetcher {
	return crateservice.NewService(crate.NewStore(cli)).FetchCrate
}

// CheckImportedCrateParameters checks the parameters pkg's plan passes each
// crate it imports against that crate's parameter schema, as an inline
// crate's are checked when it is planned. A published crate is fetched with
// fetch, at the version the import names; a module import declares no
// parameters, so it is checked without one. An import the plan passes no
// parameters, or that is disabled, is not fetched. With a nil fetch, the
// published crates it would fetch are returned unchecked.
func CheckImportedCrateParameters(ctx context.Context, pkg *InstallPackage, fetch CrateFetcher) (unchecked []string, err error) {
	for _, imp := range pkg.Imports {
		params := pkg.Plan.CrateParameters(imp.Crate)
		if !imp.Enabled || params == nil {
			continue
		}
		c := imp.ModuleCrate(pkg.Version)
		if imp.Modules == nil {
			if fetch == nil {
				unchecked = append(unchecked, imp.Crate)
				continue
			}
			if c, err = fetch(ctx, imp.Registry, imp.Crate, imp.Version); err != nil {
				return nil, fmt.Errorf("addon %s: fetch crate %s to check its parameters: %w", pkg.Name, imp.Crate, err)
			}
		}
		if err := c.CheckParameters(params); err != nil {
			return nil, fmt.Errorf("addon %s: %w", pkg.Name, err)
		}
	}
	return unchecked, nil
}
