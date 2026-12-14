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

// Package service provides a render-only addon service: it resolves an addon
// from the registry and renders its Application plus auxiliaries, without
// dispatching anything to the cluster.
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"k8s.io/utils/lru"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubevela/pkg/util/singleton"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/addon/service/api"
	pkgappfile "github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/crate"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/registry/component"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
)

type rendererImpl struct {
	cli    client.Client
	config *rest.Config

	// cache maps explicitly versioned requests to their renders, so repeat
	// requests skip registry I/O, and CUE rendering while what the render read
	// from the cluster is unchanged.
	// Unpinned requests are deliberately not cached: their empty version means
	// "latest", whose resolution can change without any request input changing.
	cache renderCache

	// resolveGroup collapses concurrent cache misses for the same key into a
	// single resolve+render call. Without it, N concurrent requests for the
	// same not-yet-cached pinned addon each pay the full registry/CUE cost
	// before any of them observes the others' write to cache.
	//
	// The shared call is detached from the leader's context (see RenderAddon):
	// it is not scoped to whichever caller happened to become the leader, so
	// one caller's cancellation or timeout cannot fail every other concurrent
	// waiter's still-valid request. renderTimeout takes over from the callers'
	// own deadlines there.
	resolveGroup singleflight.Group

	// resolveFn is a seam for tests: it defaults to r.resolveAndRender and is
	// only overridden by unit tests that count invocations. Production always
	// uses the default.
	resolveFn func(ctx context.Context, req api.AddonRequest) (*api.AddonResult, error)

	// chartVersionsFn lets unit tests list a chart's versions without a
	// chart repository. Nil reads the repository's index.
	chartVersionsFn func(ctx context.Context, repo, chart string) ([]string, error)

	// clusterFn is a seam for tests; production reads the hub's version.
	clusterFn func() (crate.Cluster, error)

	// hub is the hub's versions as last read, kept for hubFactsTTL.
	hub hubClusterCache

	// now is a seam for tests; nil is time.Now.
	now func() time.Time

	// fetchFn lets unit tests supply a pinned package without registry I/O.
	// Production uses r.fetchPackage.
	fetchFn func(ctx context.Context, req api.AddonRequest) (*pkgaddon.InstallPackage, string, error)

	// findPackagesFn lets unit tests supply a package without registry I/O.
	// Production uses pkgaddon.FindAddonPackagesDetailFromRegistry.
	findPackagesFn func(context.Context, client.Client, []string, []string) ([]*pkgaddon.WholeAddonPackage, error)

	// fetchExactFn lets unit tests resolve a pinned version without registry I/O.
	// Production uses pkgaddon.GetAddonInstallPackageFromRegistry.
	fetchExactFn func(ctx context.Context, registryName, addonName, version string) (*pkgaddon.InstallPackage, error)
}

// candidateRegistries returns the registries resolveAndRender may search for
// an addon, and separately the Git-backed ones it refused.
//
// A type: addon component resolves from an OCI registry or a Helm repository
// only. The admission webhook refuses a component that names a Git registry,
// but it cannot refuse one that names none: an empty registry means "search
// them all", and which registry wins is decided by reading each in turn over
// the network, which admission must not do. So the exclusion is applied here,
// where the search is built.
//
// A nil allowed list means "search everything", which is what an empty list
// has always meant to FindAddonPackagesDetailFromRegistry. That is the answer
// when no Git registry is configured, so the common case builds the same
// search, and costs the same one read, as it did before this restriction.
//
// When a Git registry does exist the search has to be spelled out name by
// name, and that is not free: FindAddonPackagesDetailFromRegistry answers a
// named list with one GetRegistry per name, each of which re-reads the
// registry ConfigMap, where an empty list costs a single ListRegistries. The
// price is one extra ConfigMap read per configured registry per render, paid
// only by clusters that still have a Git registry. Removing it means refusing
// Git where a registry becomes a reader instead of filtering the search input,
// which is inside pkg/addon/helper.go -- shared with `vela addon enable`, so
// out of scope here.
//
// This narrows the component path only. FindAddonPackagesDetailFromRegistry is
// shared with `vela addon enable`, which passes its own registry list and goes
// on installing from Git.
func (r *rendererImpl) candidateRegistries(ctx context.Context, requested string) (allowed, excludedGit []string, err error) {
	if requested != "" {
		// Only this one registry's kind can change the outcome, so do not pay
		// for the sorted name list.
		gitKinds, err := component.ListRegistryGitKinds(ctx, r.client())
		if err != nil {
			return nil, nil, fmt.Errorf("read the addon registries: %w", err)
		}
		if kind := gitKinds[requested]; kind != "" {
			return nil, nil, component.GitSourceUnsupportedError(
				requested, kind, component.AddonGitRemedy)
		}
		return []string{requested}, nil, nil
	}

	names, gitKinds, err := component.ListRegistrySources(ctx, r.client())
	if err != nil {
		return nil, nil, fmt.Errorf("read the addon registries: %w", err)
	}
	if len(gitKinds) == 0 {
		return nil, nil, nil
	}
	// names arrives sorted, so one pass leaves both halves sorted.
	for _, name := range names {
		if gitKinds[name] == "" {
			allowed = append(allowed, name)
		} else {
			excludedGit = append(excludedGit, name)
		}
	}
	if len(allowed) == 0 {
		// Falling through with an empty list would mean "search everything",
		// putting the Git registries straight back into the search.
		return nil, nil, fmt.Errorf("every configured addon registry is git backed (%s): %w; %s",
			strings.Join(excludedGit, ", "), component.ErrGitSourceUnsupported, component.AddonGitRemedy)
	}
	return allowed, excludedGit, nil
}

// skippedGitNote reports the Git registries left out of a search, for appending
// to a not-found error. Without it an addon that exists only in a Git registry
// reads as simply absent, when the truth is that its registry was refused.
func skippedGitNote(excludedGit []string) string {
	if len(excludedGit) == 0 {
		return ""
	}
	return fmt.Sprintf(" (skipped git registries: %s)", strings.Join(excludedGit, ", "))
}

// renderTimeout bounds one shared resolve+render. It has to be generous: the
// work behind it is a registry fetch plus a full CUE render, and exceeding it
// fails the request. It exists to stop a hung registry from pinning a
// singleflight key open forever, not to express a latency target.
const renderTimeout = 5 * time.Minute

// renderCacheSize caps how many rendered addons are retained. Entries are
// keyed on the addon, version, registry, skip-flag, and a hash of the full
// property set, so the key space is effectively unbounded -- one Application
// per tenant with per-tenant parameters mints a distinct key each -- while
// each entry holds a fully rendered Application. The cap trades the tail of
// that history, which is re-derivable, for a bounded footprint.
const renderCacheSize = 128

// renderCache is the bounded store behind rendererImpl.cache. A plain sync.Map
// has no eviction: every key ever rendered would be retained for the lifetime
// of the process. An LRU keeps the repeat-lookup benefit the cache exists for
// while bounding what it holds.
//
// Its zero value is usable, so rendererImpl remains constructible as a plain
// struct literal.
type renderCache struct {
	mu  sync.Mutex
	lru *lru.Cache
}

func (c *renderCache) load(key string) (*cachedRender, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		return nil, false
	}
	value, ok := c.lru.Get(key)
	if !ok {
		return nil, false
	}
	e, ok := value.(*cachedRender)
	return e, ok
}

func (c *renderCache) store(key string, e *cachedRender) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		c.lru = lru.New(renderCacheSize)
	}
	c.lru.Add(key, e)
}

// cachedRender is a render with what it was made from: the package, so a
// render can be redone without registry I/O, and facts, a digest of what the
// render read from the cluster. Empty facts mean it read nothing.
type cachedRender struct {
	res      *api.AddonResult
	pkg      *pkgaddon.InstallPackage
	registry string
	facts    string
}

// NewRenderer builds a render-only addon service. It reads the Kubernetes
// client and rest config from the kubevela-pkg singletons at call time, so no
// startup injection is required.
func NewRenderer() api.Renderer {
	return &rendererImpl{}
}

// Register installs the render-only addon service as the process-wide renderer
// used by the vela/addon CueX provider.
//
// Deliberately not an init(): package initialisation runs before cobra parses
// flags, so an init() could not be gated on the EnableAddonComponent feature
// gate. cmd/core calls this from run(), once the gates are known.
func Register() { api.SetDefaultRenderer(NewRenderer()) }

// crateDecider decides an inline crate against the hub vela-core runs on.
func (r *rendererImpl) crateDecider(ctx context.Context, namespace string, plan *pkgaddon.Plan) pkgaddon.CrateDecider {
	return pkgaddon.NewCrateDecider(ctx, namespace, plan, r.hubReader(), r.installedCrate(ctx))
}

// installedMemoKey holds, in a request's context, what the cluster holds of
// each crate as first read.
type installedMemoKey struct{}

type installedMemo struct {
	mu    sync.Mutex
	reads map[string][]crate.Installed
}

// withInstalledMemo gives one request a single reading of each crate's
// installed state, shared by its cache check and its render, so both judge
// the same cluster and neither lists the definitions and their users again.
func withInstalledMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(installedMemoKey{}).(*installedMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, installedMemoKey{}, &installedMemo{reads: map[string][]crate.Installed{}})
}

// installedCrate reads what the cluster holds of a crate, once per request
// when ctx carries a memo. A failed read is not kept.
func (r *rendererImpl) installedCrate(ctx context.Context) crate.InstalledReader {
	read := pkgaddon.ClusterInstalledCrate(r.client())
	memo, ok := ctx.Value(installedMemoKey{}).(*installedMemo)
	if !ok {
		return read
	}
	return func(ctx context.Context, crateName string) ([]crate.Installed, error) {
		memo.mu.Lock()
		defer memo.mu.Unlock()
		if got, ok := memo.reads[crateName]; ok {
			return got, nil
		}
		got, err := read(ctx, crateName)
		if err != nil {
			return nil, err
		}
		memo.reads[crateName] = got
		return got, nil
	}
}

// hubReader reads the hub vela-core runs on: the cluster's version, and
// vela-core's own version and feature gates.
func (r *rendererImpl) hubReader() pkgaddon.HubReader {
	return func() (crate.Cluster, crate.Facts, error) {
		cluster, err := r.hubCluster()
		if err != nil {
			return crate.Cluster{}, crate.Facts{}, err
		}
		return cluster, crateservice.HubFacts(cluster), nil
	}
}

// hubFactsTTL is how long the hub's versions are kept between reads.
const hubFactsTTL = time.Minute

// hubClusterCache is the hub's versions and when they were read.
type hubClusterCache struct {
	mu      sync.Mutex
	cluster crate.Cluster
	read    time.Time
}

// hubCluster returns the hub's versions, read again once hubFactsTTL has
// passed since the last successful read.
func (r *rendererImpl) hubCluster() (crate.Cluster, error) {
	now := time.Now
	if r.now != nil {
		now = r.now
	}
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	if !r.hub.read.IsZero() && now().Sub(r.hub.read) < hubFactsTTL {
		return r.hub.cluster, nil
	}
	cluster, err := r.readHubCluster()
	if err != nil {
		return crate.Cluster{}, err
	}
	r.hub.cluster, r.hub.read = cluster, now()
	return cluster, nil
}

// readHubCluster returns the injected cluster (tests) or reads the hub's.
func (r *rendererImpl) readHubCluster() (crate.Cluster, error) {
	if r.clusterFn != nil {
		return r.clusterFn()
	}
	return crateservice.ClusterInfo(r.restConfig())
}

// client returns the injected client (tests) or the shared singleton (production).
func (r *rendererImpl) client() client.Client {
	if r.cli != nil {
		return r.cli
	}
	return singleton.KubeClient.Get()
}

// restConfig returns the injected config (tests) or the shared singleton (production).
func (r *rendererImpl) restConfig() *rest.Config {
	if r.config != nil {
		return r.config
	}
	return singleton.KubeConfig.Get()
}

// cacheKey builds the resolve-once cache key from every input that can change
// the rendered output, including SkipVersionValidate so a validated request and
// a skipped request never alias to the same cached result, Namespace, which
// the render records on the owned Application, and Placement, which adds a
// topology to it and is copied onto its imported crates. The acknowledged
// upgrade boundaries are in it too, since waiters on one render share the
// leader's upgrade check.
//
// It reports false when the properties cannot be hashed, in which case the
// request must not participate in the cache at all: any placeholder key would be
// shared by every unhashable request and serve one caller another's render.
func cacheKey(req api.AddonRequest) (string, bool) {
	hash, ok := hashProperties(req.Properties)
	if !ok {
		return "", false
	}
	place, err := json.Marshal(req.Placement)
	if err != nil {
		return "", false
	}
	ack := slices.Clone(req.Acknowledge)
	slices.Sort(ack)
	return fmt.Sprintf("%s|%s|%s|%t|%s|%s|%s|%s", req.Name, req.Version, req.Registry, req.SkipVersionValidate, req.Namespace, hash, place, strings.Join(ack, ",")), true
}

// hashProperties returns a stable SHA-256 hex digest of the properties map.
// json.Marshal sorts map keys, so the marshaled bytes are canonical and the
// digest is order-independent. It reports false if the map cannot be marshaled,
// because there is then no value that distinguishes this request from any other
// unhashable one.
func hashProperties(properties map[string]interface{}) (string, bool) {
	b, err := json.Marshal(properties)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), true
}

// RenderAddon resolves and renders an addon. Explicit versions are cache
// keys, and a cached render that read the cluster is checked against it on
// every request; an empty version is resolved every time so a newly
// published registry version is not hidden by a stale in-process result.
func (r *rendererImpl) RenderAddon(ctx context.Context, req api.AddonRequest) (*api.AddonResult, error) {
	if req.Version == "" {
		return r.resolve(ctx, req)
	}

	key, cacheable := cacheKey(req)
	if !cacheable {
		return r.resolve(ctx, req)
	}
	if cached, ok := r.cache.load(key); ok {
		return r.current(ctx, req, key, cached)
	}

	// singleflight collapses concurrent misses on the same key into one
	// resolve+render call; every waiter receives the same *api.AddonResult
	// value, not a copy, so callers must treat it as immutable.
	v, err, _ := r.resolveGroup.Do(key, func() (any, error) {
		if cached, ok := r.cache.load(key); ok {
			return cached, nil
		}
		// Detached from ctx, then given a deadline of its own. Detached because
		// this call is shared by every concurrent waiter on the key, not just
		// the caller that happened to become the leader: a leader whose own ctx
		// is canceled must not cancel every follower's still-valid render.
		// Bounded because detaching also drops the leader's deadline, and a
		// resolve that then blocks holds the singleflight slot open, so every
		// later request for this key would queue behind it indefinitely.
		renderCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renderTimeout)
		defer cancel()
		e, err := r.resolveEntry(renderCtx, req)
		if err != nil {
			return nil, err
		}
		r.cache.store(key, e)
		return e, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*cachedRender).res, nil
}

// current returns a cached render, redone from its package when what it read
// from the cluster has changed since. The upgrade rules are checked on every
// request, since the installed version moves on.
func (r *rendererImpl) current(ctx context.Context, req api.AddonRequest, key string, e *cachedRender) (*api.AddonResult, error) {
	ctx = withInstalledMemo(ctx)
	if e.pkg != nil {
		if _, err := r.checkUpgrade(ctx, req, e.pkg, e.registry); err != nil {
			return nil, err
		}
	}
	if e.facts == "" {
		return e.res, nil
	}
	facts, err := r.clusterFacts(ctx, req, e.pkg)
	if err == nil && facts == e.facts {
		return e.res, nil
	}
	fresh, err := r.renderEntry(ctx, req, e.pkg, e.registry)
	if err != nil {
		return nil, err
	}
	r.cache.store(key, fresh)
	return fresh.res, nil
}

func (r *rendererImpl) resolve(ctx context.Context, req api.AddonRequest) (*api.AddonResult, error) {
	e, err := r.resolveEntry(ctx, req)
	if err != nil {
		return nil, err
	}
	return e.res, nil
}

func (r *rendererImpl) resolveEntry(ctx context.Context, req api.AddonRequest) (*cachedRender, error) {
	if r.resolveFn != nil {
		res, err := r.resolveFn(ctx, req)
		if err != nil {
			return nil, err
		}
		return &cachedRender{res: res}, nil
	}
	fetch := r.fetchFn
	if fetch == nil {
		fetch = r.fetchPackage
	}
	pkg, registry, err := fetch(ctx, req)
	if err != nil {
		return nil, err
	}
	return r.renderEntry(ctx, req, pkg, registry)
}

func (r *rendererImpl) renderEntry(ctx context.Context, req api.AddonRequest, pkg *pkgaddon.InstallPackage, registry string) (*cachedRender, error) {
	ctx = withInstalledMemo(ctx)
	facts, err := r.clusterFacts(ctx, req, pkg)
	if err != nil {
		return nil, err
	}
	res, err := r.renderPackage(ctx, req, pkg, registry)
	if err != nil {
		return nil, err
	}
	return &cachedRender{res: res, pkg: pkg, registry: registry, facts: facts}, nil
}

// clusterFacts digests what a render of pkg reads from the cluster: the
// version the addon's most recent version change came from, the parameters
// and scenarios its most recent parameter change came from, the hub's
// versions and feature gates, the plan, which records the crate lines and
// members kept while in use, each inline crate as decided, with what
// Applications use of it kept, the crates the addon no longer installs kept
// while in use, and the definitions kept deprecated while in use.
func (r *rendererImpl) clusterFacts(ctx context.Context, req api.AddonRequest, pkg *pkgaddon.InstallPackage) (string, error) {
	var facts struct {
		Previous           string               `json:"previous,omitempty"`
		PreviousParameters map[string]any       `json:"previousParameters,omitempty"`
		PreviousScenarios  map[string]bool      `json:"previousScenarios,omitempty"`
		Hub                *pkgaddon.HubContext `json:"hub,omitempty"`
		Plan               *pkgaddon.Plan       `json:"plan,omitempty"`
		Crates             []*crate.Crate       `json:"crates,omitempty"`
		KeptCrates         []pkgaddon.KeptCrate `json:"keptCrates,omitempty"`
		Kept               []string             `json:"kept,omitempty"`
	}
	previous, err := pkgaddon.PreviousAddonVersion(ctx, r.client(), pkg.Name, pkg.Version)
	if err != nil {
		return "", err
	}
	facts.Previous = previous
	// A copy: pkg is the cached registry package.
	read := *pkg
	read.Plan = nil
	if err := pkgaddon.ReadPreviousParameters(ctx, r.client(), &read, req.Properties); err != nil {
		return "", err
	}
	facts.PreviousParameters, facts.PreviousScenarios = read.PreviousParameters, read.PreviousScenarios
	planned, err := pkgaddon.PlanFor(ctx, pkg, req.Properties)
	if err != nil {
		return "", err
	}
	if err := pkgaddon.KeepCrateLinesInUse(ctx, r.client(), planned); err != nil {
		return "", err
	}
	facts.Plan = planned.Plan
	facts.KeptCrates = planned.KeptCrates
	rendered, err := pkgaddon.RenderDefinitions(planned, r.restConfig())
	if err != nil {
		return "", err
	}
	kept, err := r.deprecatedInUse(ctx, planned, rendered)
	if err != nil {
		return "", err
	}
	for _, d := range kept {
		facts.Kept = append(facts.Kept, d.GetKind()+"/"+d.GetName())
	}
	// Every inline crate is decided: what Applications use of it keeps lines
	// and members it would leave out, its own switched-off lines included.
	decide := r.crateDecider(ctx, req.Namespace, facts.Plan)
	for _, c := range pkg.InlineCrates {
		decided, err := decide(c)
		if err != nil {
			return "", err
		}
		facts.Crates = append(facts.Crates, decided)
	}
	if facts.Hub, err = pkgaddon.NewHubContext(r.hubReader()); err != nil {
		return "", err
	}
	b, err := json.Marshal(facts) //nolint:musttag // hashed into the cache key, never decoded
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (r *rendererImpl) resolveAndRender(ctx context.Context, req api.AddonRequest) (*api.AddonResult, error) {
	pkg, registry, err := r.fetchPackage(ctx, req)
	if err != nil {
		return nil, err
	}
	return r.renderPackage(ctx, req, pkg, registry)
}

// fetchPackage resolves the requested addon version from the registries.
func (r *rendererImpl) fetchPackage(ctx context.Context, req api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
	regs, excludedGit, err := r.candidateRegistries(ctx, req.Registry)
	if err != nil {
		return nil, "", err
	}
	findPackages := r.findPackagesFn
	if findPackages == nil {
		findPackages = pkgaddon.FindAddonPackagesDetailFromRegistry
	}
	var installPkg *pkgaddon.InstallPackage
	var registryName string

	if req.Version != "" {
		// Resolve the pin directly. Going through the latest package first would
		// make a valid pin depend on two unrelated things: that the latest release
		// loads at all, and that the registry holding the latest also holds the
		// pinned version.
		pkg, reg, err := r.resolvePinnedVersion(ctx, req.Name, req.Version, regs, excludedGit)
		if err != nil {
			return nil, "", err
		}
		installPkg, registryName = pkg, reg
	} else {
		pkgs, err := findPackages(ctx, r.client(), []string{req.Name}, regs)
		if err != nil {
			return nil, "", fmt.Errorf("addon %q not found in registries %v%s: %w",
				req.Name, regs, skippedGitNote(excludedGit), err)
		}
		if len(pkgs) == 0 {
			return nil, "", fmt.Errorf("addon %q not found in registries %v%s",
				req.Name, regs, skippedGitNote(excludedGit))
		}
		installPkg = &pkgs[0].InstallPackage
		registryName = pkgs[0].RegistryName
	}
	return installPkg, registryName, nil
}

// renderPackage renders a fetched addon package for req.
func (r *rendererImpl) renderPackage(ctx context.Context, req api.AddonRequest, installPkg *pkgaddon.InstallPackage, registryName string) (*api.AddonResult, error) {
	var err error
	resolved := installPkg.Version

	// Planned before anything else, so bad arguments are refused first; the
	// planned copy leaves the registry's package as it was.
	installPkg, err = pkgaddon.PlanFor(ctx, installPkg, req.Properties)
	if err != nil {
		return nil, err
	}
	if err := pkgaddon.KeepCrateLinesInUse(ctx, r.client(), installPkg); err != nil {
		return nil, err
	}
	if !req.SkipVersionValidate {
		if err := r.validateSystemRequirements(ctx, req.Name, installPkg); err != nil {
			return nil, err
		}
	}
	if err := pkgaddon.CheckDependenciesInstalled(ctx, r.client(), installPkg); err != nil {
		return nil, err
	}
	compared, err := r.checkUpgrade(ctx, req, installPkg, registryName)
	if err != nil {
		return nil, err
	}
	installPkg.Plan.UpgradeVersion = compared
	if installPkg.PreviousVersion, err = pkgaddon.PreviousAddonVersion(ctx, r.client(), installPkg.Name, installPkg.Version); err != nil {
		return nil, err
	}
	if installPkg.Hub, err = pkgaddon.NewHubContext(r.hubReader()); err != nil {
		return nil, err
	}
	if err := pkgaddon.ReadPreviousParameters(ctx, r.client(), installPkg, req.Properties); err != nil {
		return nil, err
	}

	app, aux, err := pkgaddon.RenderApp(ctx, installPkg, r.client(), req.Properties)
	if err != nil {
		return nil, fmt.Errorf("render addon %q: %w", req.Name, err)
	}
	if installPkg.Conditions != nil {
		if err := pkgaddon.RecordPlan(app, installPkg.Plan); err != nil {
			return nil, err
		}
	}

	if err := applyAddonPlacement(app, req.Name, req.Placement); err != nil {
		return nil, err
	}

	resourceComps, err := pkgaddon.RenderResources(installPkg, req.Properties)
	if err != nil {
		return nil, fmt.Errorf("render resources for addon %q: %w", req.Name, err)
	}
	dependsOn := componentNames(resourceComps)
	installed, err := pkgaddon.InstalledCrateComponents(ctx, r.client(), addonutil.Addon2AppName(req.Name))
	if err != nil {
		return nil, err
	}
	// An addon's crates go where the addon goes, read from its topology
	// policies, the placement's among them.
	crateComps, err := pkgaddon.RenderCrateComponents(installPkg, app.Spec.Components, dependsOn, app.Spec.Policies, installed)
	if err != nil {
		return nil, fmt.Errorf("render crate components for addon %q: %w", req.Name, err)
	}
	// Inline naming sees crateComps' names too, so no two crate components
	// share a name. The reserved entries carry no Type, so crateDeclaredBy's
	// hand-written-component check (which only looks at Type == "crate")
	// skips them: crateComps are accounted for there via addon.Imports, and
	// adding them as type: crate would count the same import twice.
	existingForInline := append([]common2.ApplicationComponent{}, app.Spec.Components...)
	for _, c := range crateComps {
		existingForInline = append(existingForInline, common2.ApplicationComponent{Name: c.Name})
	}
	// Unlike the external-import path (crate.cue's _namespace, resolved from
	// the install-namespace annotation when the type: crate component's own
	// CueX render runs later), an inline crate renders eagerly, right here,
	// so req.Namespace -- the addon's own installing namespace -- is already
	// in hand and can be passed straight through with no annotation needed.
	inlineCrateComps, err := pkgaddon.RenderInlineCrateComponents(installPkg, existingForInline, dependsOn, req.Namespace, app.Spec.Policies, r.crateDecider(ctx, req.Namespace, installPkg.Plan), installed,
		// vela-core builds no Go: an inline DefKit crate installs what the
		// vela CLI compiled into it when the addon was packaged.
		pkgaddon.NewCrateResolver(ctx, crateservice.ModuleFetcher(crate.NewStore(r.client()), ""), nil))
	if err != nil {
		return nil, fmt.Errorf("render inline crate components for addon %q: %w", req.Name, err)
	}
	keptCrateComps, err := pkgaddon.RenderKeptCrateComponents(installPkg,
		append(append(append([]common2.ApplicationComponent{}, app.Spec.Components...), crateComps...), inlineCrateComps...),
		dependsOn, req.Namespace, app.Spec.Policies)
	if err != nil {
		return nil, err
	}
	crateComps = append(crateComps, keptCrateComps...)
	if len(aux) > 0 {
		// The addon template's own outputs: block (wrapped into addon-auxiliaries
		// below) can carry arbitrary objects -- including operators/CRDs a
		// crate's Compositions rely on just as much as anything under
		// resources/ -- so a crate component must wait for it too. Its name
		// has to be predicted here, before appendAuxComponents actually creates
		// it: reserve the same name that call will end up choosing, against
		// every component already in app.Spec.Components plus every crate
		// component actually emitted (which already excludes skipped imports).
		// Inline crate components
		// need the exact same wait, for the exact same reason.
		used := make(map[string]bool, len(app.Spec.Components)+len(crateComps)+len(inlineCrateComps))
		for _, c := range app.Spec.Components {
			used[c.Name] = true
		}
		for _, c := range crateComps {
			used[c.Name] = true
		}
		for _, c := range inlineCrateComps {
			used[c.Name] = true
		}
		auxName := uniqueComponentName(addonAuxiliariesComponentName, used)
		for i := range crateComps {
			crateComps[i].DependsOn = append(crateComps[i].DependsOn, auxName)
		}
		for i := range inlineCrateComps {
			inlineCrateComps[i].DependsOn = append(inlineCrateComps[i].DependsOn, auxName)
		}
	}
	app.Spec.Components = append(app.Spec.Components, crateComps...)
	app.Spec.Components = append(app.Spec.Components, inlineCrateComps...)

	// Pod scheduling for type: addon is the outer affinity trait on the
	// installing Application (universal trait). Imperative CLI still uses
	// AttachSchedulingTrait via the Installer.

	groups, err := r.auxComponents(ctx, installPkg, req.Properties)
	if err != nil {
		return nil, fmt.Errorf("render auxiliaries for addon %q: %w", req.Name, err)
	}
	// The addon template's own outputs (RenderApp's aux) have no fixed category,
	// so they go into a catch-all component.
	groups = append(groups, auxComponent{name: addonAuxiliariesComponentName, objects: aux})
	if app.Spec.Workflow == nil {
		// A definition may name a kind the addon's own resources or outputs
		// serve, and the definition webhook refuses a kind the cluster does
		// not serve yet. An addon's own workflow places them behind its steps
		// instead.
		for i := range groups {
			if groups[i].name == addonDefinitionsComponentName {
				groups[i].after = append(slices.Clone(dependsOn), addonAuxiliariesComponentName)
			}
		}
	}

	setAddonRegistryLabel(app, registryName)
	setCrateInstallNamespace(app, req.Namespace)

	appMap, err := runtime.DefaultUnstructuredConverter.ToUnstructured(app)
	if err != nil {
		return nil, err
	}
	appMap["apiVersion"] = "core.oam.dev/v1beta1"
	appMap["kind"] = "Application"
	pkgaddon.DropEmptyWorkflow(appMap)

	auxNames, groupNames := appendAuxComponents(appMap, groups)
	ensureAddonComponentStateKeepPolicy(appMap)
	var before, after []string
	for _, name := range auxNames {
		if name == groupNames[addonDefinitionsComponentName] {
			after = append(after, name)
		} else {
			before = append(before, name)
		}
	}
	after = append(after, componentNames(crateComps)...)
	after = append(after, componentNames(inlineCrateComps)...)
	if err := pkgaddon.PlaceAddedComponents(appMap, before, after); err != nil {
		return nil, fmt.Errorf("render addon %q: %w", req.Name, err)
	}
	sanitizeManifest(appMap)
	suppressLastAppliedConfig(appMap)

	return &api.AddonResult{
		ResolvedVersion: resolved,
		Registry:        registryName,
		Application:     appMap,
	}, nil
}

func setAddonRegistryLabel(app metav1.Object, registryName string) {
	labels := app.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[oam.LabelAddonRegistry] = registryName
	app.SetLabels(labels)
}

// setCrateInstallNamespace records the installing Application's namespace on
// the owned addon Application. That Application always lives in vela-system, so
// a type: crate component inside it reads its namespace from here instead of
// from its own context. Nothing is recorded when the namespace is unknown, and
// the crates then install into vela-system.
func setCrateInstallNamespace(app metav1.Object, namespace string) {
	if namespace == "" {
		return
	}
	annotations := app.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[oam.AnnotationCrateInstallNamespace] = namespace
	app.SetAnnotations(annotations)
}

// sanitizeManifest removes the root status subresource and every
// metadata.creationTimestamp (recursively, including nested objects such as the
// resources inside a k8s-objects component) so the manifest completes cleanly
// as CUE.
func sanitizeManifest(m map[string]interface{}) {
	delete(m, "status")
	stripCreationTimestamp(m)
}

func stripCreationTimestamp(v interface{}) {
	switch t := v.(type) {
	case map[string]interface{}:
		if meta, ok := t["metadata"].(map[string]interface{}); ok {
			delete(meta, "creationTimestamp")
		}
		for _, val := range t {
			stripCreationTimestamp(val)
		}
	case []interface{}:
		for _, item := range t {
			stripCreationTimestamp(item)
		}
	}
}

// suppressLastAppliedConfig marks the rendered Application so the dispatcher
// skips recording app.oam.dev/last-applied-configuration on it. The full
// desired spec is already durably captured per-generation in the
// ApplicationRevision, so this second dispatch-time copy is redundant - and
// for a resource-heavy addon (e.g. one bundling several CRDs), folding every
// manifest into a single Application can make that copy alone exceed
// Kubernetes' 256KiB per-object annotation limit, failing the apply outright.
func suppressLastAppliedConfig(m map[string]interface{}) {
	metadata, ok := m["metadata"].(map[string]interface{})
	if !ok {
		metadata = map[string]interface{}{}
		m["metadata"] = metadata
	}
	annotations, ok := metadata["annotations"].(map[string]interface{})
	if !ok {
		annotations = map[string]interface{}{}
		metadata["annotations"] = annotations
	}
	annotations[oam.AnnotationLastAppliedConfig] = "skip"
}

const addonComponentStateKeepPolicyName = "addon-component-state-keep"

// addonAuxiliariesComponentName is the catch-all k8s-objects component that wraps
// the addon template's own outputs: block. Shared between the dependsOn
// computation in resolveAndRender and the auxComponent this name is built from,
// so the two never drift apart.
const addonAuxiliariesComponentName = "addon-auxiliaries"

// addonDefinitionsComponentName holds the definitions an addon ships other
// than its workflow step definitions, which go in
// appfile.CarriedDefinitionsComponent.
const addonDefinitionsComponentName = "addon-definitions"

// ensureAddonComponentStateKeepPolicy disables the legacy implicit apply-once
// behavior for component-installed addons unless the addon declares its own.
func ensureAddonComponentStateKeepPolicy(m map[string]interface{}) {
	spec, ok := m["spec"].(map[string]interface{})
	if !ok {
		spec = map[string]interface{}{}
		m["spec"] = spec
	}
	policies, _ := spec["policies"].([]interface{})
	usedNames := make(map[string]struct{}, len(policies))
	for _, item := range policies {
		policy, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if policyType, _ := policy["type"].(string); policyType == v1alpha1.ApplyOncePolicyType {
			return
		}
		if name, _ := policy["name"].(string); name != "" {
			usedNames[name] = struct{}{}
		}
	}

	name := addonComponentStateKeepPolicyName
	for suffix := 2; ; suffix++ {
		if _, found := usedNames[name]; !found {
			break
		}
		name = fmt.Sprintf("%s-%d", addonComponentStateKeepPolicyName, suffix)
	}
	spec["policies"] = append(policies, map[string]interface{}{
		"name":       name,
		"type":       v1alpha1.ApplyOncePolicyType,
		"properties": map[string]interface{}{"enable": false},
	})
}

// validateSystemRequirements checks the addon's SystemRequirements, then
// the requirements its plan applies, against the running environment. When the rest config is nil (e.g. in unit tests) the
// check is skipped with a logged note, since a discovery client cannot be built.
func (r *rendererImpl) validateSystemRequirements(ctx context.Context, name string, installPkg *pkgaddon.InstallPackage) error {
	cfg := r.restConfig()
	if cfg == nil {
		klog.InfoS("skipping addon system requirement check: no rest config available", "addon", name)
		return nil
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return fmt.Errorf("build discovery client for addon %q version check: %w", name, err)
	}
	if err := pkgaddon.ValidateSystemRequirements(ctx, installPkg.SystemRequirements, r.client(), dc); err != nil {
		return fmt.Errorf("addon %q does not meet system requirements: %w", name, err)
	}
	if installPkg.Plan != nil {
		return pkgaddon.CheckConditionalRequirements(ctx, r.client(), dc, installPkg, installPkg.Plan)
	}
	return nil
}

// fetchExactVersion resolves a specific addon version from the named registry.
func (r *rendererImpl) fetchExactVersion(ctx context.Context, registryName, addonName, version string) (*pkgaddon.InstallPackage, error) {
	if r.fetchExactFn != nil {
		return r.fetchExactFn(ctx, registryName, addonName, version)
	}
	return pkgaddon.GetAddonInstallPackageFromRegistry(ctx, r.client(), registryName, addonName, version)
}

// auxComponent is one k8s-objects component to append to the addon Application.
// Each corresponds to a category of auxiliary the dispatcher normally applies
// alongside the addon Application.
type auxComponent struct {
	name    string
	objects []*unstructured.Unstructured
	// after names the components this one waits for, by component name or
	// by the name of another group; a group that renders nothing is skipped.
	after []string
}

// auxComponents renders the addon's definition, config-template, schema, view
// and args-secret objects and returns them grouped by category, in a
// deterministic order.
func (r *rendererImpl) auxComponents(ctx context.Context, installPkg *pkgaddon.InstallPackage, properties map[string]interface{}) ([]auxComponent, error) {
	rendered, err := pkgaddon.RenderDefinitions(installPkg, r.restConfig())
	if err != nil {
		return nil, err
	}
	defs := pkgaddon.ApplyingDefinitions(installPkg.Plan, rendered)
	kept, err := r.deprecatedInUse(ctx, installPkg, rendered)
	if err != nil {
		return nil, err
	}
	defs = append(defs, kept...)
	configTemplates, err := pkgaddon.RenderConfigTemplates(ctx, installPkg, r.client())
	if err != nil {
		return nil, err
	}
	schemas, err := pkgaddon.RenderDefinitionSchema(installPkg)
	if err != nil {
		return nil, err
	}
	schemas = pkgaddon.ApplyingSchemas(installPkg.Plan, rendered, schemas)
	if len(kept) > 0 {
		schemas, err = r.keptSchemas(ctx, installPkg, kept, schemas)
		if err != nil {
			return nil, err
		}
	}
	views, err := pkgaddon.RenderViews(ctx, installPkg)
	if err != nil {
		return nil, err
	}
	// Only render the args Secret when there are arguments, or previous ones,
	// to remember, matching the install path, which applies the Secret for a
	// parameterized addon and deletes it otherwise. Rendering it
	// unconditionally would leave every addon component carrying a Secret
	// holding the literal "{}".
	var secretObjs []*unstructured.Unstructured
	if len(properties) > 0 || installPkg.PreviousParameters != nil {
		if secret := pkgaddon.RenderArgsSecret(installPkg, properties); secret != nil {
			secretObjs = []*unstructured.Unstructured{secret}
		}
	}
	var stepDefs, otherDefs []*unstructured.Unstructured
	for _, d := range defs {
		if d.GetKind() == "WorkflowStepDefinition" {
			stepDefs = append(stepDefs, d)
		} else {
			otherDefs = append(otherDefs, d)
		}
	}
	return []auxComponent{
		{name: pkgappfile.CarriedDefinitionsComponent, objects: stepDefs},
		{name: addonDefinitionsComponentName, objects: otherDefs},
		{name: "addon-config-templates", objects: configTemplates},
		{name: "addon-schemas", objects: schemas},
		{name: "addon-views", objects: views},
		{name: "addon-secret", objects: secretObjs},
	}, nil
}

// appendAuxComponents wraps each non-empty group as a k8s-objects component,
// appends it to the Application's spec.components and returns the names it
// gave them, in order and by group name. Each auxiliary object is sanitized (status + creationTimestamp)
// before nesting so the manifest completes cleanly as CUE.
func appendAuxComponents(appMap map[string]interface{}, groups []auxComponent) ([]string, map[string]string) {
	var names []string
	spec, ok := appMap["spec"].(map[string]interface{})
	if !ok {
		spec = map[string]interface{}{}
		appMap["spec"] = spec
	}
	comps, _ := spec["components"].([]interface{})

	// The auxiliary names below are fixed, so an addon whose own template happens
	// to author a component with one of those names would produce a duplicate and
	// fail Application validation. Reserve whatever the addon already used and
	// suffix around it.
	used := make(map[string]bool, len(comps))
	for _, item := range comps {
		comp, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if name, _ := comp["name"].(string); name != "" {
			used[name] = true
		}
	}

	type rendered struct {
		name  string
		objs  []interface{}
		after []string
	}
	groupName := map[string]string{}
	var out []rendered
	for _, g := range groups {
		objs := make([]interface{}, 0, len(g.objects))
		for _, o := range g.objects {
			if o == nil {
				continue
			}
			sanitizeManifest(o.Object)
			objs = append(objs, o.Object)
		}
		if len(objs) == 0 {
			continue // omit empty categories
		}
		name := uniqueComponentName(g.name, used)
		used[name] = true
		groupName[g.name] = name
		out = append(out, rendered{name: name, objs: objs, after: g.after})
	}
	isGroup := map[string]bool{}
	for _, g := range groups {
		isGroup[g.name] = true
	}
	for _, r := range out {
		names = append(names, r.name)
		comp := map[string]interface{}{
			"name":       r.name,
			"type":       "k8s-objects",
			"properties": map[string]interface{}{"objects": r.objs},
		}
		var dependsOn []interface{}
		for _, a := range r.after {
			switch {
			case groupName[a] != "":
				dependsOn = append(dependsOn, groupName[a])
			case !isGroup[a]:
				dependsOn = append(dependsOn, a)
			}
		}
		if len(dependsOn) > 0 {
			comp["dependsOn"] = dependsOn
		}
		comps = append(comps, comp)
	}
	spec["components"] = comps
	return names, groupName
}

// componentNames returns the Name of each component, in order. Used to turn
// the addon's rendered resource-tier components into the dependsOn list for
// its auto-generated type: crate components.
func componentNames(comps []common2.ApplicationComponent) []string {
	names := make([]string, 0, len(comps))
	for _, c := range comps {
		names = append(names, c.Name)
	}
	return names
}

// uniqueComponentName returns base, or base with the lowest numeric suffix that is
// not already taken. Mirrors the name de-duplication ensureAddonComponentStateKeepPolicy
// does for policies.
func uniqueComponentName(base string, used map[string]bool) string {
	if !used[base] {
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", base, suffix)
		if !used[candidate] {
			return candidate
		}
	}
}

// resolvePinnedVersion loads an exact addon version, trying each candidate registry
// in order and returning the first that serves it. An empty candidate list means
// every configured registry.
//
// Registries that do not have the version are skipped rather than fatal, so an
// addon present in several registries resolves from whichever one actually
// publishes the pin.
func (r *rendererImpl) resolvePinnedVersion(ctx context.Context, addonName, version string, candidates, excludedGit []string) (*pkgaddon.InstallPackage, string, error) {
	if len(candidates) == 0 {
		regs, err := pkgaddon.NewRegistryDataStore(r.client()).ListRegistries(ctx)
		if err != nil {
			return nil, "", fmt.Errorf("list addon registries: %w", err)
		}
		// Re-derive the refusal rather than trusting the empty list: an empty
		// candidates means candidateRegistries had nothing to exclude, but
		// this expansion reads the registries again and a Git one added in
		// between would otherwise be searched.
		for _, reg := range regs {
			if component.GitFamilySource(reg) != "" {
				excludedGit = append(excludedGit, reg.Name)
				continue
			}
			candidates = append(candidates, reg.Name)
		}
	}
	if len(candidates) == 0 {
		return nil, "", fmt.Errorf("addon %q version %q cannot be resolved: no addon registries are configured", addonName, version)
	}

	var errs []error
	for _, regName := range candidates {
		pkg, err := r.fetchExactVersion(ctx, regName, addonName, version)
		if err != nil {
			errs = append(errs, fmt.Errorf("registry %q: %w", regName, err))
			continue
		}
		return pkg, regName, nil
	}
	return nil, "", fmt.Errorf("addon %q version %q not found in registries %v%s: %w",
		addonName, version, candidates, skippedGitNote(excludedGit), errors.Join(errs...))
}

// deprecatedInUse is each definition the plan leaves out that Applications
// still use, kept in addon-definitions, marked deprecated.
func (r *rendererImpl) deprecatedInUse(ctx context.Context, pkg *pkgaddon.InstallPackage, rendered []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	return pkgaddon.DeprecatedInUse(ctx, r.client(), addonutil.Addon2AppName(pkg.Name), oam.DeprecatedByAddon(pkg.Name, pkg.Version), pkg.Plan, rendered)
}

// keptSchemas adds back the UI schemas of the definitions kept deprecated:
// the addon's own, or, for a definition the addon no longer ships a schema
// for, the one the addon Application applied.
func (r *rendererImpl) keptSchemas(ctx context.Context, pkg *pkgaddon.InstallPackage, kept, schemas []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	all, err := pkgaddon.RenderDefinitionSchema(pkg)
	if err != nil {
		return nil, err
	}
	var unshipped []*unstructured.Unstructured
	for _, d := range kept {
		shipped := false
		for _, s := range all {
			if strings.HasSuffix(s.GetName(), "-uischema-"+d.GetName()) {
				schemas = append(schemas, s)
				shipped = true
			}
		}
		if !shipped {
			unshipped = append(unshipped, d)
		}
	}
	installed, err := pkgaddon.InstalledSchemas(ctx, r.client(), addonutil.Addon2AppName(pkg.Name), unshipped)
	if err != nil {
		return nil, err
	}
	return append(schemas, installed...), nil
}

// checkUpgrade applies the addon's upgrade rules to the move from the
// installed addon, and returns the version compared.
func (r *rendererImpl) checkUpgrade(ctx context.Context, req api.AddonRequest, pkg *pkgaddon.InstallPackage, registry string) (string, error) {
	compared, note, err := pkgaddon.CheckUpgrade(ctx, r.client(), pkg, req.Properties, pkgaddon.UpgradeInputs{
		Acknowledged:  req.Acknowledge,
		ChartVersions: r.chartVersionsFn,
		AddonVersions: func() []string { return pkgaddon.AddonVersionsIn(ctx, r.client(), registry, pkg.Name) },
	})
	if note != "" {
		klog.Warningf("addon %s: %s", pkg.Name, note)
	}
	return compared, err
}
