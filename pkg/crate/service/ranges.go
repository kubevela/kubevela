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
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"golang.org/x/sync/singleflight"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// RangeResolveInterval is how long a range keeps the version it resolved to
// before the registry's tags are listed again.
const RangeResolveInterval = 10 * time.Minute

// tagLister lists the versions name is published under in a registry.
type tagLister func(ctx context.Context, reg *component.Registry, name string) ([]string, error)

// rangeListTimeout bounds a shared range listing, which runs apart from the
// context of whichever caller started it.
const rangeListTimeout = 2 * time.Minute

// rangeCache remembers what each range resolved to, and when.
type rangeCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]rangeEntry
	flight  singleflight.Group
	// joined, when set, is called once a caller is waiting on a listing.
	joined func()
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
// RangeResolveInterval old, else resolves it again; concurrent callers naming
// key share a single resolve. The listing runs on its own context, bounded by
// rangeListTimeout, so a caller that gives up returns ctx's error without
// failing the others. An entry's interval starts when its resolve returns. A
// failure is not kept.
func (c *rangeCache) resolve(ctx context.Context, key string, resolve func(context.Context) (string, error)) (string, error) {
	if version, ok := c.fresh(key); ok {
		return version, nil
	}
	ch := c.flight.DoChan(key, func() (any, error) {
		if version, ok := c.fresh(key); ok {
			return version, nil
		}
		listCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rangeListTimeout)
		defer cancel()
		version, err := resolve(listCtx)
		if err != nil {
			return "", err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		now := c.now()
		for k, old := range c.entries {
			if now.Sub(old.at) >= RangeResolveInterval {
				delete(c.entries, k)
			}
		}
		c.entries[key] = rangeEntry{version: version, at: now}
		return version, nil
	})
	if c.joined != nil {
		c.joined()
	}
	select {
	case r := <-ch:
		if r.Err != nil {
			return "", r.Err
		}
		return r.Val.(string), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// fresh returns the version key resolved to, while that is less than
// RangeResolveInterval old.
func (c *rangeCache) fresh(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || c.now().Sub(e.at) >= RangeResolveInterval {
		return "", false
	}
	return e.version, true
}

func (c *rangeCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]rangeEntry{}
}

// exactVersion is version itself unless it is a range, which resolves to the
// highest matching version the registry lists for name; where the source has
// no lookup of its own, an empty version is the highest release. kind names
// what is fetched, for the error.
func (s *Service) exactVersion(ctx context.Context, reg *component.Registry, src packageSource, kind, name, version string) (string, error) {
	rng := version
	if version == "" && src.latestByRange() {
		rng = latestRange
	}
	if !naming.IsVersionRange(rng) {
		return version, nil
	}
	cache := s.ranges
	if cache == nil {
		cache = ranges
	}
	exact, err := cache.resolve(ctx, crateCacheKey(reg, name, rng), func(ctx context.Context) (string, error) {
		var tags []string
		var err error
		if s.listTags != nil {
			tags, err = s.listTags(ctx, reg, name)
		} else {
			tags, err = src.versions(ctx, name)
		}
		if err != nil {
			return "", fmt.Errorf("registry %q: %s %s: list the versions range %q chooses from: %w", reg.Name, kind, name, rng, err)
		}
		exact, err := naming.ResolveRange(rng, tags)
		if err != nil {
			return "", fmt.Errorf("registry %q: %s %s: %w", reg.Name, kind, name, err)
		}
		return exact, nil
	})
	// A caller that gives up gets its context's bare error; one the listing
	// returned already names the range.
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) && err.Error() == ctxErr.Error() {
		return "", fmt.Errorf("registry %q: %s %s: list the versions range %q chooses from: %w", reg.Name, kind, name, rng, err)
	}
	return exact, err
}

// latestRange matches every release, for the highest of them.
const latestRange = ">=0.0.0"

// ListVersions lists the versions of name published in a configured
// registry, newest first. A tag that is not a semver version is left out.
// An empty registry is the default one.
func (s *Service) ListVersions(ctx context.Context, registry, name string) ([]string, error) {
	reg, err := crate.ResolveRegistry(ctx, s.store, registry)
	if err != nil {
		return nil, err
	}
	var tags []string
	if s.listTags != nil {
		tags, err = s.listTags(ctx, &reg, name)
	} else {
		var src packageSource
		if src, err = s.sourceFor(&reg); err == nil {
			tags, err = src.versions(ctx, name)
		}
	}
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
