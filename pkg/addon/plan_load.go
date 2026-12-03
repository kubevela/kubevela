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
)

// LoadInstallPackage reads addon name at version from registry r, as enabling
// it does, without installing anything, and refuses a package enabling would
// refuse for its metadata. An empty version is the latest.
func LoadInstallPackage(ctx context.Context, cli client.Client, r Registry, cache *Cache, name, version string) (*InstallPackage, error) {
	h := NewAddonInstaller(ctx, cli, nil, nil, nil, &r, nil, cache, nil)
	pkg, err := h.loadInstallPackage(name, version)
	if err != nil {
		return nil, err
	}
	if err := validateAddonPackage(pkg); err != nil {
		return nil, fmt.Errorf("invalid addon package %s: %w", name, err)
	}
	return pkg, nil
}
