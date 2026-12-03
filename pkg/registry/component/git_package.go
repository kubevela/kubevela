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

package component

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"
)

// The tag formats a git crate registry publishes a package version under.
const (
	// GitTagNameVersion tags each package version <name>-<version>, so one
	// repository holds many packages. It is the default.
	GitTagNameVersion = "{name}-{version}"
	// GitTagVersion tags each version v<version>, for a repository whose
	// packages are released together.
	GitTagVersion = "v{version}"
)

// ErrGitPackageTooLarge means a git fetch passed maxGitFetchBytes.
var ErrGitPackageTooLarge = NewError("git fetch is larger than the crate registry limit")

// maxGitFetchBytes caps what one git fetch may download, 50 MiB.
var maxGitFetchBytes int64 = 50 << 20

const (
	gitListTimeout  = 30 * time.Second
	gitFetchTimeout = 2 * time.Minute
	// gitLFSPointer starts every Git LFS pointer file.
	gitLFSPointer = "version https://git-lfs.github.com/spec/"
)

// setMaxGitFetchBytesForTest swaps the fetch cap and returns its restore.
func setMaxGitFetchBytesForTest(n int64) func() {
	previous := maxGitFetchBytes
	maxGitFetchBytes = n
	return func() { maxGitFetchBytes = previous }
}

// ValidGitTagFormat reports whether format is one a git crate registry takes;
// empty is the default.
func ValidGitTagFormat(format string) bool {
	return format == "" || format == GitTagNameVersion || format == GitTagVersion
}

// CheckGitRegistryURL refuses a git crate registry URL that is not https, or
// plain http without a token, with a host.
func CheckGitRegistryURL(rawURL string, hasToken bool) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("git registry URL %q must be an https URL: %w", rawURL, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if hasToken {
			return fmt.Errorf("git registry URL %q uses http:// and carries a token; use https", rawURL)
		}
	default:
		return fmt.Errorf("git registry URL %q must use https (or http without a token)", rawURL)
	}
	if u.Host == "" {
		return fmt.Errorf("git registry URL %q has no host", rawURL)
	}
	return nil
}

// PackageTag is the tag version of package name is published under.
func (g *GitAddonSource) PackageTag(name, version string) string {
	return PackageTag(g.TagFormat, name, version)
}

// PackageTag is the tag version of package name is published under in a
// repository tagging with format, GitTagNameVersion when empty.
func PackageTag(format, name, version string) string {
	if format == GitTagVersion {
		return "v" + version
	}
	return name + "-" + version
}

// PackageVersions are the versions of package name among tags, in a
// repository tagging with format.
func PackageVersions(format, name string, tags map[string]string) []string {
	prefix := name + "-"
	if format == GitTagVersion {
		prefix = "v"
	}
	var versions []string
	for tag := range tags {
		version, ok := strings.CutPrefix(tag, prefix)
		if !ok {
			continue
		}
		if _, err := semver.StrictNewVersion(version); err == nil {
			versions = append(versions, version)
		}
	}
	return versions
}

func (g *GitAddonSource) auth() transport.AuthMethod {
	if g.Token == "" {
		return nil
	}
	return &githttp.BasicAuth{Username: "git", Password: g.Token}
}

// gitTags lists the repository's tags, each with the commit it names.
func gitTags(ctx context.Context, g *GitAddonSource) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitListTimeout)
	defer cancel()
	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{g.URL}})
	refs, err := remote.ListContext(ctx, &git.ListOptions{Auth: g.auth(), PeelingOption: git.AppendPeeled})
	if err != nil {
		return nil, fmt.Errorf("list tags of %s: %w", g.URL, err)
	}
	tags := map[string]string{}
	peeled := map[string]string{}
	for _, ref := range refs {
		if !ref.Name().IsTag() || ref.Type() != plumbing.HashReference {
			continue
		}
		name := ref.Name().Short()
		if base, ok := strings.CutSuffix(name, "^{}"); ok {
			peeled[base] = ref.Hash().String()
			continue
		}
		tags[name] = ref.Hash().String()
	}
	for name, commit := range peeled {
		tags[name] = commit
	}
	return tags, nil
}

// ListGitPackageVersions lists the versions package name is tagged at.
func ListGitPackageVersions(ctx context.Context, g *GitAddonSource, name string) (_ []string, err error) {
	defer func() { err = redactURLs(err) }()
	tags, err := gitTags(ctx, g)
	if err != nil {
		return nil, err
	}
	return PackageVersions(g.TagFormat, name, tags), nil
}

// GitPackageCommit is the revision version of package name is tagged at: the
// commit, or the annotated tag object when the server does not peel it.
func GitPackageCommit(ctx context.Context, g *GitAddonSource, name, version string) (_ string, err error) {
	defer func() { err = redactURLs(err) }()
	tags, err := gitTags(ctx, g)
	if err != nil {
		return "", err
	}
	tag := g.PackageTag(name, version)
	commit, ok := tags[tag]
	if !ok {
		return "", fmt.Errorf("tag %s of %s: %w", tag, g.URL, ErrPackageNotExist)
	}
	return commit, nil
}

// FetchGitPackage reads the package's directory (see packageTree) at the tag of version,
// keyed by path relative to it. The fetch is shallow, downloads at most
// maxGitFetchBytes, and reads no submodule or Git LFS content. A non-empty
// commit must be what GitPackageCommit reported for the tag.
func FetchGitPackage(ctx context.Context, g *GitAddonSource, name, version, commit string) (_ map[string][]byte, err error) {
	defer func() { err = redactURLs(err) }()
	ctx, cancel := context.WithTimeout(ctx, gitFetchTimeout)
	defer cancel()
	tag := g.PackageTag(name, version)
	st := &cappedStorage{Storage: memory.NewStorage(), limit: maxGitFetchBytes}
	repo, err := git.CloneContext(ctx, st, nil, &git.CloneOptions{
		URL:           g.URL,
		Auth:          g.auth(),
		ReferenceName: plumbing.NewTagReferenceName(tag),
		SingleBranch:  true,
		Depth:         1,
		Tags:          git.NoTags,
	})
	if err != nil {
		if errors.Is(err, ErrGitPackageTooLarge) {
			return nil, fmt.Errorf("fetch %s at %s: %w (%d MiB)", g.URL, tag, ErrGitPackageTooLarge, maxGitFetchBytes>>20)
		}
		if errors.Is(err, git.NoMatchingRefSpecError{}) || errors.Is(err, plumbing.ErrReferenceNotFound) {
			return nil, fmt.Errorf("tag %s of %s: %w", tag, g.URL, ErrPackageNotExist)
		}
		return nil, fmt.Errorf("fetch %s at %s: %w", g.URL, tag, err)
	}
	ref, c, err := tagCommit(repo, tag)
	if err != nil {
		return nil, fmt.Errorf("fetch %s at %s: %w", g.URL, tag, err)
	}
	if commit != "" && c.Hash.String() != commit && ref.String() != commit {
		return nil, fmt.Errorf("tag %s of %s moved from %s to %s while it was read", tag, g.URL, commit, c.Hash)
	}
	root, err := c.Tree()
	if err != nil {
		return nil, err
	}
	dir, tree, err := g.packageTree(root, name)
	if err != nil {
		if errors.Is(err, object.ErrDirectoryNotFound) {
			return nil, fmt.Errorf("%s at tag %s of %s: %w", dir, tag, g.URL, ErrPackageNotExist)
		}
		return nil, err
	}
	files := map[string][]byte{}
	err = tree.Files().ForEach(func(f *object.File) error {
		content, err := f.Contents()
		if err != nil {
			return fmt.Errorf("read %s: %w", path.Join(dir, f.Name), err)
		}
		if strings.HasPrefix(content, gitLFSPointer) {
			return fmt.Errorf("%s is a Git LFS pointer; crate registries do not read Git LFS content", path.Join(dir, f.Name))
		}
		files[f.Name] = []byte(content)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// packageTree is the directory holding package name: <path>/<name>, or, with
// the v{version} tag format, <path> itself when <path>/<name> does not exist,
// so a one-crate repository can keep its crate at the root.
func (g *GitAddonSource) packageTree(root *object.Tree, name string) (string, *object.Tree, error) {
	dir := path.Join(g.Path, name)
	tree, err := root.Tree(dir)
	if !errors.Is(err, object.ErrDirectoryNotFound) || g.TagFormat != GitTagVersion {
		return dir, tree, err
	}
	if g.Path == "" {
		return dir, root, nil
	}
	if tree, err := root.Tree(g.Path); err == nil {
		return g.Path, tree, nil
	}
	return dir, nil, err
}

// tagCommit is what tag names, a commit or an annotated tag object, and the
// commit it resolves to.
func tagCommit(repo *git.Repository, tag string) (plumbing.Hash, *object.Commit, error) {
	ref, err := repo.Reference(plumbing.NewTagReferenceName(tag), true)
	if err != nil {
		return plumbing.ZeroHash, nil, err
	}
	if t, err := repo.TagObject(ref.Hash()); err == nil {
		c, err := t.Commit()
		return ref.Hash(), c, err
	}
	c, err := repo.CommitObject(ref.Hash())
	return ref.Hash(), c, err
}

// cappedStorage refuses objects past limit bytes in all.
type cappedStorage struct {
	*memory.Storage
	limit, used int64
}

func (s *cappedStorage) SetEncodedObject(obj plumbing.EncodedObject) (plumbing.Hash, error) {
	s.used += obj.Size()
	if s.used > s.limit {
		return plumbing.ZeroHash, ErrGitPackageTooLarge
	}
	return s.Storage.SetEncodedObject(obj)
}
