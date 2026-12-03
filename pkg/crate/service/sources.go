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

// What a package is, for the files that mark it and for errors.
const (
	kindCrate  = "crate"
	kindModule = "module"
)

// packageSource reads crates and modules from one kind of registry.
type packageSource interface {
	// versions lists the versions name is published at.
	versions(ctx context.Context, name string) ([]string, error)
	// revision names what the registry holds for name at version, or
	// returns component.ErrRevisionUnsupported.
	revision(ctx context.Context, name, version, lastKnown string) (string, error)
	// read returns the package's tree, read at revision when it is known.
	read(ctx context.Context, kind, name, version, revision string) (fs.FS, error)
	// latestByRange reports whether an empty version means the highest
	// version listed, rather than one the source chooses itself.
	latestByRange() bool
}

// readerBuilder builds a reader over a git repository read through its API or
// an OSS bucket: at ref when set, finding packages by packageFile when set.
type readerBuilder func(reg *component.Registry, ref, packageFile string) (component.AsyncReader, error)

func buildReader(reg *component.Registry, ref, packageFile string) (component.AsyncReader, error) {
	var opts []component.ReaderOption
	if ref != "" {
		opts = append(opts, component.WithRef(ref))
	}
	if packageFile != "" {
		opts = append(opts, component.WithPackageFile(packageFile))
	}
	return reg.BuildReader(opts...)
}

// sourceFor picks how reg is read. A git registry in the crate list is a
// repository read with git; one in the addon list is a GitHub repository read
// through its API, as addons read it.
func (s *Service) sourceFor(reg *component.Registry) (packageSource, error) {
	switch {
	case reg.OCIChartSource() != nil:
		return ociSource{s: s, reg: reg}, nil
	case reg.Git != nil && reg.AddedAs() != component.AddonRegistries:
		return gitSource{reg: reg}, nil
	case reg.ChartRepositorySource() != nil:
		return chartRepoSource{reg: reg}, nil
	case component.GitFamilySource(*reg) != "":
		return apiGitSource{reg: reg, reader: s.readerBuilder()}, nil
	case reg.OSS != nil:
		return ossSource{reg: reg, reader: s.readerBuilder()}, nil
	}
	return nil, fmt.Errorf("registry %q has no supported source", reg.Name)
}

func (s *Service) readerBuilder() readerBuilder {
	if s.reader != nil {
		return s.reader
	}
	return buildReader
}

// notPublished reports a package version the registry does not hold.
func notPublished(reg *component.Registry, kind, name, version string, err error) error {
	return fmt.Errorf("registry %q: %s %s@%s is not published: %w: %w", reg.Name, kind, name, version, crate.ErrCrateNotFound, err)
}

// ociSource reads Helm charts from an OCI registry.
type ociSource struct {
	s   *Service
	reg *component.Registry
}

func (o ociSource) versions(ctx context.Context, name string) ([]string, error) {
	return component.ListOCIChartTags(ctx, *o.reg, name)
}

func (o ociSource) revision(ctx context.Context, name, version, lastKnown string) (string, error) {
	// An oci:// registry answers with its manifest digest. The two spellings
	// OCIChartSource also accepts, http:// and a bare host, are not oci:// to
	// OCISource, so PackageRevision reports ErrRevisionUnsupported for those.
	return o.reg.PackageRevision(ctx, name, version, lastKnown)
}

func (o ociSource) read(ctx context.Context, kind, name, version, _ string) (fs.FS, error) {
	bufs, err := o.s.pullChart(ctx, o.reg, name, version)
	if err != nil {
		// Each package is its own repository in an OCI registry, so one never
		// published is a missing repository, which the tag listing reports
		// before any pull.
		if component.IsOCIRepositoryNotFound(err) {
			if kind == kindModule {
				return nil, fmt.Errorf("module %s@%s is not published to registry %q: %w", name, version, o.reg.Name, crate.ErrCrateNotFound)
			}
			return nil, fmt.Errorf("registry %q: crate %q is not published to this registry: %w", o.reg.Name, name, crate.ErrCrateNotFound)
		}
		if kind == kindModule {
			return nil, fmt.Errorf("registry %q: module %s@%s: %w", o.reg.Name, name, version, err)
		}
		return nil, fmt.Errorf("registry %q: %w", o.reg.Name, err)
	}
	return memoryFS(o.reg, bufsReader(name, bufs), name)
}

func (ociSource) latestByRange() bool { return false }

// gitSource reads tags of a repository with git.
type gitSource struct {
	reg *component.Registry
}

func (g gitSource) versions(ctx context.Context, name string) ([]string, error) {
	return component.ListGitPackageVersions(ctx, g.reg.Git, name)
}

func (g gitSource) revision(ctx context.Context, name, version, _ string) (string, error) {
	return gitRevision(ctx, g.reg, name, version)
}

func (g gitSource) read(ctx context.Context, kind, name, version, revision string) (fs.FS, error) {
	return gitFS(ctx, g.reg, revision, kind, name, version)
}

func (gitSource) latestByRange() bool { return true }

// chartRepoSource reads charts listed in a Helm chart repository's index.
type chartRepoSource struct {
	reg *component.Registry
}

func (c chartRepoSource) versions(ctx context.Context, name string) ([]string, error) {
	return component.ListChartRepositoryVersions(ctx, *c.reg, name)
}

func (c chartRepoSource) revision(ctx context.Context, name, version, _ string) (string, error) {
	rev, err := component.ChartRepositoryRevision(ctx, *c.reg, name, version)
	if goerrors.Is(err, component.ErrPackageNotExist) {
		return "", notPublished(c.reg, "package", name, version, err)
	}
	return rev, err
}

func (c chartRepoSource) read(ctx context.Context, kind, name, version, _ string) (fs.FS, error) {
	bufs, err := component.PullChartRepositoryFiles(ctx, *c.reg, name, version)
	if err != nil {
		if goerrors.Is(err, component.ErrPackageNotExist) {
			return nil, notPublished(c.reg, kind, name, version, err)
		}
		return nil, fmt.Errorf("registry %q: %s %s@%s: %w", c.reg.Name, kind, name, version, err)
	}
	return memoryFS(c.reg, bufsReader(name, bufs), name)
}

func (chartRepoSource) latestByRange() bool { return true }

// apiGitSource reads tags of a GitHub, Gitee or GitLab repository through
// its API: a package is <path>/<name> at the tag of its version.
type apiGitSource struct {
	reg    *component.Registry
	reader readerBuilder
}

func (a apiGitSource) tagFormat() string {
	if a.reg.Git != nil {
		return a.reg.Git.TagFormat
	}
	return ""
}

func (a apiGitSource) tags(ctx context.Context) (map[string]string, error) {
	r, err := a.reader(a.reg, "", "")
	if err != nil {
		return nil, fmt.Errorf("registry %q: %w", a.reg.Name, err)
	}
	lister, ok := r.(component.TagLister)
	if !ok {
		return nil, fmt.Errorf("registry %q cannot list its tags", a.reg.Name)
	}
	return lister.ListTags(ctx)
}

func (a apiGitSource) versions(ctx context.Context, name string) ([]string, error) {
	tags, err := a.tags(ctx)
	if err != nil {
		return nil, err
	}
	return component.PackageVersions(a.tagFormat(), name, tags), nil
}

func (a apiGitSource) revision(ctx context.Context, name, version, _ string) (string, error) {
	tags, err := a.tags(ctx)
	if err != nil {
		return "", err
	}
	tag := component.PackageTag(a.tagFormat(), name, version)
	commit, ok := tags[tag]
	if !ok {
		return "", notPublished(a.reg, "package", name, version, fmt.Errorf("no tag %s: %w", tag, component.ErrPackageNotExist))
	}
	return commit, nil
}

func (a apiGitSource) read(_ context.Context, kind, name, version, revision string) (fs.FS, error) {
	tag := component.PackageTag(a.tagFormat(), name, version)
	ref := revision
	if ref == "" {
		ref = tag
	}
	r, err := a.reader(a.reg, ref, "")
	if err != nil {
		return nil, fmt.Errorf("registry %q: %w", a.reg.Name, err)
	}
	lister, ok := r.(component.PackageLister)
	if !ok {
		return nil, fmt.Errorf("registry %q cannot list one package", a.reg.Name)
	}
	meta, err := lister.ListPackage(name)
	if err != nil {
		if goerrors.Is(err, component.ErrPackageNotExist) {
			return nil, notPublished(a.reg, kind, name, version, fmt.Errorf("tag %s: %w", tag, err))
		}
		return nil, fmt.Errorf("registry %q: %s %s@%s: %w", a.reg.Name, kind, name, version, err)
	}
	fsys, err := metaFS(r, meta, name)
	if err != nil {
		return nil, fmt.Errorf("registry %q: %w", a.reg.Name, err)
	}
	return fsys, nil
}

func (apiGitSource) latestByRange() bool { return true }

// ossSource reads an OSS bucket, which holds one copy of each package as
// addons read it: a crate at the version its _crate.cue declares.
type ossSource struct {
	reg    *component.Registry
	reader readerBuilder
}

func (o ossSource) versions(ctx context.Context, name string) ([]string, error) {
	c, err := o.readCrate(ctx, name)
	if err != nil {
		return nil, err
	}
	return []string{c.Version}, nil
}

func (ossSource) revision(context.Context, string, string, string) (string, error) {
	return "", component.ErrRevisionUnsupported
}

func (o ossSource) read(ctx context.Context, kind, name, version, _ string) (fs.FS, error) {
	if kind == kindModule {
		return nil, fmt.Errorf("registry %q: module %s@%s: an OSS bucket holds one unversioned copy of a module; publish modules to an OCI registry, a Helm chart repository or a git repository", o.reg.Name, name, version)
	}
	fsys, c, err := o.crateTree(ctx, name)
	if err != nil {
		return nil, err
	}
	if version != "" && c.Version != version {
		return nil, fmt.Errorf("registry %q holds %s at %s only, not %s: %w", o.reg.Name, name, c.Version, version, crate.ErrCrateNotFound)
	}
	return fsys, nil
}

func (ossSource) latestByRange() bool { return false }

func (o ossSource) readCrate(ctx context.Context, name string) (*crate.Crate, error) {
	_, c, err := o.crateTree(ctx, name)
	return c, err
}

func (o ossSource) crateTree(_ context.Context, name string) (fs.FS, *crate.Crate, error) {
	r, err := o.reader(o.reg, "", "_crate.cue")
	if err != nil {
		return nil, nil, fmt.Errorf("registry %q: %w", o.reg.Name, err)
	}
	fsys, err := readerFS(r, name)
	if err != nil {
		return nil, nil, fmt.Errorf("registry %q: %w", o.reg.Name, err)
	}
	c, err := crate.ParseCrate(fsys)
	if err != nil {
		return nil, nil, fmt.Errorf("registry %q, crate %q: %w", o.reg.Name, name, err)
	}
	return fsys, c, nil
}
