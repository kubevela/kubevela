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

package service

import (
	"context"
	goerrors "errors"
	"fmt"
	"io/fs"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// gitRevision is the commit the tag of name at version names in a git registry.
func gitRevision(ctx context.Context, reg *component.Registry, name, version string) (string, error) {
	commit, err := component.GitPackageCommit(ctx, reg.Git, name, version)
	if err != nil {
		return "", gitError(reg, name, version, err)
	}
	return commit, nil
}

// gitFS reads a package at the tag of version from a git registry, at
// revision when it is known. kind names what is read, for the error.
func gitFS(ctx context.Context, reg *component.Registry, revision, kind, name, version string) (fs.FS, error) {
	files, err := component.FetchGitPackage(ctx, reg.Git, name, version, revision)
	if err != nil {
		return nil, gitError(reg, name, version, err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("registry %q: %s %s@%s is empty", reg.Name, kind, name, version)
	}
	return MapFS(files), nil
}

// gitError names the registry and package, and reports a missing tag or
// directory as a package that is not published.
func gitError(reg *component.Registry, name, version string, err error) error {
	if goerrors.Is(err, component.ErrPackageNotExist) {
		return fmt.Errorf("registry %q: %s@%s is not published (tag %s): %w: %w",
			reg.Name, name, version, reg.Git.PackageTag(name, version), crate.ErrCrateNotFound, err)
	}
	return fmt.Errorf("registry %q: %s@%s: %w", reg.Name, name, version, err)
}
