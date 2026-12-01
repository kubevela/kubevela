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
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// RangeResolveInterval is how long a range keeps the version it resolved to
// before the registry's tags are listed again.
const RangeResolveInterval = 10 * time.Minute

// tagLister lists the versions name is published under in a registry.
type tagLister func(ctx context.Context, reg *component.Registry, name string) ([]string, error)

// rangeCache remembers what each range resolved to, and when.
type rangeCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]rangeEntry
}

type rangeEntry struct {
	version string
	at      time.Time
}

func newRangeCache(now func() time.Time) *rangeCache {
	return &rangeCache{now: now, entries: map[string]rangeEntry{}}
}

// ranges is package scoped for the reason crateCache is.
var ranges = newRangeCache(time.Now)

// resolve returns the version key last resolved to while that is less than
// RangeResolveInterval old, else resolves it again. A failure is not kept.
func (c *rangeCache) resolve(key string, resolve func() (string, error)) (string, error) {
	c.mu.Lock()
	e, ok := c.entries[key]
	now := c.now()
	c.mu.Unlock()
	if ok && now.Sub(e.at) < RangeResolveInterval {
		return e.version, nil
	}
	version, err := resolve()
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, old := range c.entries {
		if now.Sub(old.at) >= RangeResolveInterval {
			delete(c.entries, k)
		}
	}
	c.entries[key] = rangeEntry{version: version, at: now}
	return version, nil
}

func (c *rangeCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]rangeEntry{}
}

// exactVersion is version itself unless it is a range, which resolves to the
// highest matching version the registry lists for name; from a git registry
// an empty version is the highest release. kind names what is fetched, for
// the error.
func (s *Service) exactVersion(ctx context.Context, reg *component.Registry, kind, name, version string) (string, error) {
	rng := version
	if version == "" && reg.Git != nil {
		// A git registry has no tag lookup of its own to choose the highest.
		rng = latestRange
	}
	if !naming.IsVersionRange(rng) {
		return version, nil
	}
	cache := s.ranges
	if cache == nil {
		cache = ranges
	}
	return cache.resolve(crateCacheKey(reg, name, rng), func() (string, error) {
		list := s.listTags
		if list == nil {
			list = registryTags
		}
		tags, err := list(ctx, reg, name)
		if err != nil {
			return "", fmt.Errorf("registry %q: %s %s: list the versions range %q chooses from: %w", reg.Name, kind, name, rng, err)
		}
		exact, err := naming.ResolveRange(rng, tags)
		if err != nil {
			return "", fmt.Errorf("registry %q: %s %s: %w", reg.Name, kind, name, err)
		}
		return exact, nil
	})
}

// latestRange matches every release, for the highest of them.
const latestRange = ">=0.0.0"

// registryTags lists the versions published in reg.
func registryTags(ctx context.Context, reg *component.Registry, name string) ([]string, error) {
	switch {
	case reg.Git != nil:
		return component.ListGitPackageVersions(ctx, reg.Git, name)
	case reg.OCIChartSource() != nil:
		return component.ListOCIChartTags(ctx, *reg, name)
	}
	return nil, fmt.Errorf("registry %q cannot list versions", reg.Name)
}

// ListVersions lists the versions of name published in a configured
// registry, newest first. A tag that is not a semver version is left out.
// An empty registry is the default one.
func (s *Service) ListVersions(ctx context.Context, registry, name string) ([]string, error) {
	reg, err := crate.ResolveRegistry(ctx, s.store, registry)
	if err != nil {
		return nil, err
	}
	list := s.listTags
	if list == nil {
		list = registryTags
	}
	tags, err := list(ctx, &reg, name)
	if err != nil {
		return nil, fmt.Errorf("registry %q: crate %s: list its versions: %w", reg.Name, name, err)
	}
	versions := make([]*semver.Version, 0, len(tags))
	for _, t := range tags {
		if v, err := semver.StrictNewVersion(t); err == nil {
			versions = append(versions, v)
		}
	}
	sort.Sort(sort.Reverse(semver.Collection(versions)))
	out := make([]string, len(versions))
	for i, v := range versions {
		out[i] = v.Original()
	}
	return out, nil
}
