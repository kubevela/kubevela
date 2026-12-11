/*
Copyright 2021 The KubeVela Authors.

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

// Package service fetches a crate from a registry and parses it into a
// crate.Crate, server-side, for the type: crate render path. It reuses the
// shared registry transports and the Registry model; it does not reuse the
// addon parsing/packaging layer.
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	goerrors "errors"
	"fmt"
	"io/fs"
	"strings"

	"helm.sh/helm/v3/pkg/chart/loader"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/registry/component"
	"github.com/oam-dev/kubevela/pkg/utils"
)

// Service fetches crates. It resolves registries through crate.ResolveRegistry
// over a component.RegistryDataStore, reusing its default policy, token
// loading, and not-found reporting.
type Service struct {
	store component.RegistryDataStore
	// pullChart is wired to the real OCI transport by NewService and
	// overridden by tests.
	pullChart ociChartPuller
	// revision names what the registry holds without reading it, so a
	// reconcile that finds it unchanged reads nothing. Nil means ask the
	// registry; tests set a fake, and one that cannot report a revision
	// returns ErrRevisionUnsupported so every fetch reads.
	revision packageRevisioner
	// listTags lists the versions a range chooses from. Nil means ask the
	// registry; tests set a fake.
	listTags tagLister
	// ranges remembers what each range resolved to. Nil means the package's.
	ranges *rangeCache
	// reader builds the reader over a GitHub, Gitee or GitLab repository or
	// an OSS bucket. Nil means the registry's own; tests set a fake.
	reader readerBuilder
}

// packageRevisioner names the current revision of one package in a registry.
type packageRevisioner func(ctx context.Context, reg *component.Registry, name, version, lastKnown string) (string, error)

// NewService wires the real registry transports. In production the store is
// crate.NewStore(cli): the crate registries, then the addon registries.
func NewService(store component.RegistryDataStore) *Service {
	return &Service{store: store, pullChart: pullCrateChart}
}

// FetchCrate resolves the registry, fetches the crate's files into an fs.FS,
// and parses them. Resolution is crate.ResolveRegistry: an empty name selects
// the sole crate registry or the "catalog" default, and unknown names report
// the configured registries (wrapping ErrRegistryNotFound).
//
// version selects the crate package version (the tag vela crate publish
// writes from _crate.cue's version field), or is a range resolved to the
// highest matching published version. The crate's Origin records where it was
// read from.
func (s *Service) FetchCrate(ctx context.Context, registry, crateName, version string) (*crate.Crate, error) {
	c, err := s.fetchCrate(ctx, registry, crateName, version)
	return c, redactErr(err)
}

func (s *Service) fetchCrate(ctx context.Context, registry, crateName, version string) (*crate.Crate, error) {
	if err := naming.CheckCrateName(crateName, "the crate request"); err != nil {
		return nil, err
	}
	reg, err := crate.ResolveRegistry(ctx, s.store, registry)
	if err != nil {
		return nil, err
	}
	src, err := s.sourceFor(&reg)
	if err != nil {
		return nil, err
	}
	requested := version
	if version, err = s.exactVersion(ctx, &reg, src, kindCrate, crateName, version); err != nil {
		return nil, err
	}
	parsed, err := s.loadCrate(ctx, &reg, src, crateName, version)
	if err != nil {
		return nil, err
	}
	if parsed.Name != crateName || (version != "" && strings.TrimPrefix(parsed.Version, "v") != strings.TrimPrefix(version, "v")) {
		return nil, fmt.Errorf("registry %q: the crate %q at %s declares itself %s@%s in _crate.cue",
			reg.Name, crateName, version, parsed.Name, parsed.Version)
	}
	out := *parsed
	origin := *parsed.Origin
	if requested != version {
		origin.Range = requested
	}
	out.Origin = &origin
	return &out, nil
}

// revisionOf names what reg holds for name at version, through the test seam
// when one is set.
func (s *Service) revisionOf(ctx context.Context, reg *component.Registry, src packageSource, name, version, lastKnown string) (string, error) {
	if s.revision != nil {
		return s.revision(ctx, reg, name, version, lastKnown)
	}
	return src.revision(ctx, name, version, lastKnown)
}

// loadCrate reads crateName at an exact version, or the highest when version
// is empty, through the revision cache.
func (s *Service) loadCrate(ctx context.Context, reg *component.Registry, src packageSource, crateName, version string) (*crate.Crate, error) {
	// The render path runs on every reconcile of every Application that names
	// this crate, so what it costs the registry is what matters here. Reading
	// the crate is skipped entirely whenever the registry reports the same
	// revision it was read at.
	return crateCache.Load(
		crateCacheKey(reg, crateName, version),
		func(lastKnown string) (string, error) {
			return s.revisionOf(ctx, reg, src, crateName, version, lastKnown)
		},
		func(revision string) (*crate.Crate, error) {
			// Read at the revision that was checked, so the files parsed here
			// are the ones that revision names.
			at := reg.AtRevision(revision)
			atSrc, err := s.sourceFor(&at)
			if err != nil {
				return nil, err
			}
			fsys, err := atSrc.read(ctx, kindCrate, crateName, version, revision)
			if err != nil {
				return nil, err
			}
			parsed, err := crate.ParseCrate(fsys)
			if err != nil {
				return nil, fmt.Errorf("registry %q, crate %q: %w", reg.Name, crateName, err)
			}
			parsed.Origin = &crate.Source{Name: crateName, Version: parsed.Version, Registry: reg.Name, Revision: revision}
			return parsed, nil
		},
	)
}

// crateCache holds parsed crates by the registry revision they were read at.
// It is package scoped because production builds a Service per call
// (rendererImpl.fetch), so a cache on the Service would never see a second hit.
var crateCache = component.NewRevisionCache[*crate.Crate](component.DefaultRevisionCacheSize)

// ResetCrateCache empties the crate, module and range caches. It exists for tests, which would
// otherwise carry a crate from one case into the next.
func ResetCrateCache() {
	crateCache.Reset()
	moduleCache.Reset()
	ranges.reset()
}

// FetchModule fetches the definition module a crate line names as its source,
// from the registry named as a crate's is, at the exact version given or the
// highest a range matches. It is cached by the registry revision it was read
// at, like a crate, and carries that revision.
func (s *Service) FetchModule(ctx context.Context, registry, name, version string) (*crate.Module, error) {
	m, err := s.fetchModule(ctx, registry, name, version)
	return m, redactErr(err)
}

func (s *Service) fetchModule(ctx context.Context, registry, name, version string) (*crate.Module, error) {
	if err := naming.CheckCrateName(name, "the module request"); err != nil {
		return nil, err
	}
	reg, err := crate.ResolveRegistry(ctx, s.store, registry)
	if err != nil {
		return nil, err
	}
	src, err := s.sourceFor(&reg)
	if err != nil {
		return nil, err
	}
	if version, err = s.exactVersion(ctx, &reg, src, kindModule, name, version); err != nil {
		return nil, err
	}
	return moduleCache.Load(
		crateCacheKey(&reg, name, version),
		func(lastKnown string) (string, error) {
			return s.revisionOf(ctx, &reg, src, name, version, lastKnown)
		},
		func(revision string) (*crate.Module, error) {
			at := reg.AtRevision(revision)
			atSrc, err := s.sourceFor(&at)
			if err != nil {
				return nil, err
			}
			fsys, err := atSrc.read(ctx, kindModule, name, version, revision)
			if err != nil {
				return nil, err
			}
			m, err := crate.ParseModule(fsys, name, version)
			if err != nil {
				return nil, fmt.Errorf("registry %q, module %s@%s: %w", reg.Name, name, version, err)
			}
			m.Revision = revision
			return m, nil
		},
	)
}

// moduleCache holds parsed modules by the registry revision they were read
// at, package scoped for the reason crateCache is.
var moduleCache = component.NewRevisionCache[*crate.Module](component.DefaultRevisionCacheSize)

// crateCacheKey identifies what was read, which is more than the crate name:
// it is that crate, at that version, out of that source, read with those
// credentials. The credentials are in the key as a digest so that rotating a
// token invalidates what the old one could see, without the secret itself
// reaching a map key, a log line, or a metric label.
func crateCacheKey(reg *component.Registry, crateName, version string) string {
	source, secret := cacheSource(reg)
	sum := sha256.Sum256([]byte(secret))
	return strings.Join([]string{reg.Name, string(reg.AddedAs()), source, crateName, version, hex.EncodeToString(sum[:8])}, "|")
}

// cacheSource is where reg reads from and the credential it reads with.
func cacheSource(reg *component.Registry) (source, secret string) {
	switch {
	case reg.OCIChartSource() != nil:
		oci := reg.OCIChartSource()
		return "oci|" + oci.URL, oci.Username + "|" + oci.Token
	case reg.Helm != nil:
		return "helm|" + reg.Helm.URL, reg.Helm.Username + "|" + reg.Helm.Password
	case reg.Git != nil:
		return "git|" + reg.Git.URL + "|" + reg.Git.Path + "|" + reg.Git.TagFormat, reg.Git.Token
	case reg.Gitee != nil:
		return "gitee|" + reg.Gitee.URL + "|" + reg.Gitee.Path, reg.Gitee.Token
	case reg.Gitlab != nil:
		return "gitlab|" + reg.Gitlab.URL + "|" + reg.Gitlab.Repo + "|" + reg.Gitlab.Path, reg.Gitlab.Token
	case reg.OSS != nil:
		return "oss|" + reg.OSS.Endpoint + "|" + reg.OSS.Bucket + "|" + reg.OSS.Path, ""
	}
	return "unknown", ""
}

// readerFS is the source->tree adapter. It reads the crate's files from a
// component.AsyncReader and assembles a MapFS keyed crate-root-relative.
func readerFS(r component.AsyncReader, crateName string) (fs.FS, error) {
	meta, err := component.ListPackageMeta(r, crateName)
	if err != nil {
		if goerrors.Is(err, component.ErrPackageNotExist) {
			return nil, fmt.Errorf("crate %q not found in registry: %w", crateName, crate.ErrCrateNotFound)
		}
		return nil, fmt.Errorf("list crates: %w", err)
	}
	return metaFS(r, meta, crateName)
}

// metaFS reads the files meta lists. It uses RelativePath (not the raw item
// path) because that is the reader-agnostic path ReadFile accepts: it returns
// "<name>/<rel>", and metaFS strips the "<name>/" prefix.
func metaFS(r component.AsyncReader, meta component.SourceMeta, name string) (fs.FS, error) {
	prefix := name + "/"
	files := MapFS{}
	for _, item := range meta.Items {
		if item.GetType() != component.FileType {
			continue
		}
		readPath := r.RelativePath(item)
		rel := strings.TrimPrefix(readPath, prefix)
		if rel == "" || rel == readPath {
			continue // not under the package root
		}
		content, err := r.ReadFile(readPath)
		if err != nil {
			return nil, fmt.Errorf("%s %q: read %s: %w", kindCrate, name, readPath, err)
		}
		files[rel] = []byte(content)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("crate %q is empty", name)
	}
	return files, nil
}

// bufsReader wraps a pulled chart's files as a reader.
func bufsReader(name string, bufs []*loader.BufferedFile) component.AsyncReader {
	return &component.MemoryReader{Name: name, Files: bufs}
}

// memoryFS is readerFS over a pulled chart, naming the registry on failure.
func memoryFS(reg *component.Registry, r component.AsyncReader, name string) (fs.FS, error) {
	fsys, err := readerFS(r, name)
	if err != nil {
		return nil, fmt.Errorf("registry %q: %w", reg.Name, err)
	}
	return fsys, nil
}

type ociChartPuller func(ctx context.Context, reg *component.Registry, crateName, version string) ([]*loader.BufferedFile, error)

// pullCrateChart pulls the package's Helm-chart OCI artifact (same semantics
// as vela addon push) and returns its buffered files, paths relative to the
// chart. version "" resolves the highest semver tag; a non-existent tag
// surfaces as a pull error naming the package and tag.
func pullCrateChart(ctx context.Context, reg *component.Registry, crateName, version string) ([]*loader.BufferedFile, error) {
	buffered, err := component.PullOCIChartFiles(ctx, *reg, crateName, version)
	if err != nil {
		return nil, fmt.Errorf("crate %q: pull OCI chart: %w", crateName, err)
	}
	return buffered, nil
}

// redactedError is an error whose message has every URL's userinfo removed,
// since a fetch error reaches an Application's status, which tenants read.
// It still unwraps to the original, so errors.Is sees through it.
type redactedError struct{ err error }

func (e redactedError) Error() string { return utils.RedactURLUserinfo(e.err.Error()) }
func (e redactedError) Unwrap() error { return e.err }

// redactErr wraps err in a redactedError when its message carries userinfo.
func redactErr(err error) error {
	if err == nil || utils.RedactURLUserinfo(err.Error()) == err.Error() {
		return err
	}
	return redactedError{err: err}
}
