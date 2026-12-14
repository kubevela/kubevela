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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

// depChart is one addon version a test Helm repository serves.
type depChart struct {
	name, version string
	deps          []string
	// broken lists the version in the index but fails its download.
	broken bool
}

// newDepHelmRepo serves charts as an HTTP Helm repository.
func newDepHelmRepo(t *testing.T, charts ...depChart) *httptest.Server {
	t.Helper()
	index := "apiVersion: v1\nentries:\n"
	byName := map[string][]depChart{}
	var order []string
	for _, c := range charts {
		if _, ok := byName[c.name]; !ok {
			order = append(order, c.name)
		}
		byName[c.name] = append(byName[c.name], c)
	}
	archives := map[string]depChart{}
	for _, name := range order {
		index += "  " + name + ":\n"
		for _, c := range byName[name] {
			file := fmt.Sprintf("%s-%s.tgz", c.name, c.version)
			index += fmt.Sprintf("  - name: %s\n    version: %s\n    urls: [%s]\n", c.name, c.version, file)
			if !c.broken {
				archives[file] = c
			}
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := strings.TrimPrefix(req.URL.Path, "/")
		if path == "index.yaml" {
			_, _ = w.Write([]byte(index))
			return
		}
		c, ok := archives[path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(depChartArchive(t, c))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func depChartArchive(t *testing.T, c depChart) []byte {
	t.Helper()
	meta := fmt.Sprintf("name: %s\nversion: %s\n", c.name, c.version)
	if len(c.deps) > 0 {
		meta += "dependencies:\n"
		for _, d := range c.deps {
			meta += "- name: " + d + "\n"
		}
	}
	files := map[string]string{
		c.name + "/metadata.yaml": meta,
		c.name + "/template.yaml": "apiVersion: core.oam.dev/v1beta1\nkind: Application\nmetadata:\n  name: addon-" + c.name + "\n  namespace: vela-system\nspec:\n  components: []\n",
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content))}))
		_, err := tw.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

// depInstaller enables addons from own, with others as the other configured
// registries, as the CLI does.
func depInstaller(t *testing.T, own *Registry, others []Registry, opts ...InstallOption) (*Installer, client.Client) {
	t.Helper()
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()
	ds := NewRegistryDataStore(cli)
	require.NoError(t, ds.AddRegistry(context.Background(), *own))
	for _, r := range others {
		require.NoError(t, ds.AddRegistry(context.Background(), r))
	}
	h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, own, nil, NewCache(nil), others, opts...)
	h.skipVersionValidate = true
	return &h, cli
}

func depParent(deps ...*Dependency) *InstallPackage {
	return &InstallPackage{Meta: Meta{Name: "parent", Version: "1.0.0", Dependencies: deps}}
}

// depInstalledFrom returns the registry and version the dependency was
// installed from, or fails the test when it was not installed.
func depInstalledFrom(t *testing.T, cli client.Client, name string) (registry, version string) {
	t.Helper()
	app, err := FetchAddonRelatedApp(context.Background(), cli, name)
	require.NoError(t, err, "dependency %s is not installed", name)
	return app.Labels[oam.LabelAddonRegistry], app.Labels[oam.LabelAddonVersion]
}

func notInstalled(t *testing.T, cli client.Client, name string) {
	t.Helper()
	_, err := FetchAddonRelatedApp(context.Background(), cli, name)
	assert.Error(t, err, "dependency %s was installed", name)
}

func depHelmRegistry(name, url string) Registry {
	return Registry{Name: name, Helm: &HelmSource{URL: url}}
}

// The addon's own registry has the dependency, so its versions decide and it
// serves it, whatever another registry advertises.
func TestDependencyComesFromTheOwnRegistryWhenItHasIt(t *testing.T) {
	own := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"})
	other := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.5.0"})
	ownReg := depHelmRegistry("own", own.URL)
	h, cli := depInstaller(t, &ownReg, []Registry{depHelmRegistry("a-other", other.URL)})

	require.NoError(t, h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d", Version: ">=1.0.0"})))

	registry, version := depInstalledFrom(t, cli, "dep-d")
	assert.Equal(t, "own", registry)
	assert.Equal(t, "1.0.0", version)
}

// A failure to download from the own registry is reported; the dependency is
// not taken from another registry instead.
func TestDependencyDoesNotFallThroughWhenTheOwnRegistryFails(t *testing.T) {
	own := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0", broken: true})
	other := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"})
	ownReg := depHelmRegistry("own", own.URL)
	h, cli := depInstaller(t, &ownReg, []Registry{depHelmRegistry("a-other", other.URL)})

	err := h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"}))

	require.Error(t, err)
	notInstalled(t, cli, "dep-d")
}

// The own registry has the dependency, but no version the addon accepts. The
// install stops and says where a matching version is, instead of taking it.
func TestDependencyWithNoMatchingOwnVersionNamesTheOtherRegistry(t *testing.T) {
	own := newDepHelmRepo(t, depChart{name: "dep-d", version: "0.9.0"})
	other := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.5.0"})
	ownReg := depHelmRegistry("own", own.URL)
	h, cli := depInstaller(t, &ownReg, []Registry{depHelmRegistry("a-other", other.URL)})

	err := h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d", Version: ">=1.0.0"}))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon parent has unresolvable dependency dep-d", "the existing message stays")
	assert.Contains(t, err.Error(), "registry a-other has dep-d 1.5.0")
	assert.Contains(t, err.Error(), `vela addon enable a-other/dep-d --version 1.5.0`)
	notInstalled(t, cli, "dep-d")
}

// When the own registry does not have the dependency, the highest matching
// version comes from the registry that has it, not from the first registry
// by name.
func TestDependencyComesFromTheRegistryWithTheVersion(t *testing.T) {
	ownReg := depHelmRegistry("own", newDepHelmRepo(t, depChart{name: "unrelated", version: "1.0.0"}).URL)
	b := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"})
	c := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.2.0"})
	h, cli := depInstaller(t, &ownReg, []Registry{depHelmRegistry("b", b.URL), depHelmRegistry("c", c.URL)})

	require.NoError(t, h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"})))

	registry, version := depInstalledFrom(t, cli, "dep-d")
	assert.Equal(t, "c", registry)
	assert.Equal(t, "1.2.0", version)
}

// A dependency only another registry has is installed from it, as before.
func TestDependencyOnlyInAnotherRegistryIsInstalledFromIt(t *testing.T) {
	ownReg := depHelmRegistry("own", newDepHelmRepo(t, depChart{name: "unrelated", version: "1.0.0"}).URL)
	other := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"})
	h, cli := depInstaller(t, &ownReg, []Registry{depHelmRegistry("a-other", other.URL)})

	require.NoError(t, h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"})))

	registry, _ := depInstalledFrom(t, cli, "dep-d")
	assert.Equal(t, "a-other", registry)
}

// A dependency installed from another registry resolves its own dependencies
// from that registry first.
func TestNestedDependencyComesFromTheDependencysRegistry(t *testing.T) {
	ownReg := depHelmRegistry("own", newDepHelmRepo(t, depChart{name: "dep-e", version: "9.0.0"}).URL)
	s := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0", deps: []string{"dep-e"}}, depChart{name: "dep-e", version: "1.0.0"})
	h, cli := depInstaller(t, &ownReg, []Registry{depHelmRegistry("s", s.URL)})

	require.NoError(t, h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"})))

	registry, _ := depInstalledFrom(t, cli, "dep-d")
	assert.Equal(t, "s", registry)
	registry, version := depInstalledFrom(t, cli, "dep-e")
	assert.Equal(t, "s", registry, "dep-d's registry has dep-e")
	assert.Equal(t, "1.0.0", version)
}

func depListing(name string, own bool, addons map[string][]string) *registryListing {
	l := &registryListing{reg: &Registry{Name: name}, own: own, addons: itemInfoMap{}}
	for addon, versions := range addons {
		l.addons[addon] = ItemInfo{Name: addon, AvailableVersions: versions}
	}
	return l
}

func candidateNames(cs []sourceCandidate) []string {
	var res []string
	for _, c := range cs {
		res = append(res, c.from.reg.Name+"/"+c.version)
	}
	return res
}

func TestDependencyCandidates(t *testing.T) {
	cases := map[string]struct {
		dep           Dependency
		installed     itemInfoMap
		installedFrom string
		listings      []*registryListing
		want          []string
	}{
		"own has it: only own, at its own version": {
			dep: Dependency{Name: "d", Version: ">=1.0.0"},
			listings: []*registryListing{
				depListing("own", true, map[string][]string{"d": {"1.0.0"}}),
				depListing("a", false, map[string][]string{"d": {"1.5.0"}}),
			},
			want: []string{"own/1.0.0"},
		},
		"own spells its tags with v": {
			dep:      Dependency{Name: "d"},
			listings: []*registryListing{depListing("own", true, map[string][]string{"d": {"v1.0.0", "v0.9.0"}})},
			want:     []string{"own/v1.0.0"},
		},
		"own lacks it: others by version, ties in registry order": {
			dep: Dependency{Name: "d"},
			listings: []*registryListing{
				depListing("own", true, nil),
				depListing("b", false, map[string][]string{"d": {"1.0.0"}}),
				depListing("c", false, map[string][]string{"d": {"1.2.0"}}),
				depListing("d", false, map[string][]string{"d": {"1.0.0"}}),
			},
			want: []string{"c/1.2.0", "b/1.0.0", "d/1.0.0"},
		},
		"a registry with no matching version is not a candidate": {
			dep: Dependency{Name: "d", Version: ">=1.1.0"},
			listings: []*registryListing{
				depListing("own", true, nil),
				depListing("b", false, map[string][]string{"d": {"1.0.0"}}),
				depListing("c", false, map[string][]string{"d": {"1.2.0"}}),
			},
			want: []string{"c/1.2.0"},
		},
		"installed: from the registry it came from, at its version": {
			dep:           Dependency{Name: "d"},
			installed:     itemInfoMap{"d": {Name: "d", AvailableVersions: []string{"1.2.0"}}},
			installedFrom: "b",
			listings: []*registryListing{
				depListing("own", true, map[string][]string{"d": {"1.0.0"}}),
				depListing("b", false, map[string][]string{"d": {"1.2.0"}}),
			},
			want: []string{"b/1.2.0"},
		},
		"a registry with no version that parses is not a candidate": {
			dep: Dependency{Name: "d"},
			listings: []*registryListing{
				depListing("own", true, nil),
				depListing("b", false, map[string][]string{"d": {"1.0.0"}}),
				depListing("c", false, map[string][]string{"d": {"latest"}}),
			},
			want: []string{"b/1.0.0"},
		},
		"installed and its registry unknown: every registry at the installed version, own first": {
			dep:       Dependency{Name: "d"},
			installed: itemInfoMap{"d": {Name: "d", AvailableVersions: []string{"1.0.0"}}},
			listings:  []*registryListing{depListing("own", true, nil), depListing("b", false, nil)},
			want:      []string{"own/1.0.0", "b/1.0.0"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := dependencyCandidates(tc.dep, tc.installed, tc.installedFrom, tc.listings)
			require.NoError(t, err)
			assert.Equal(t, tc.want, candidateNames(got))
		})
	}
}

// The confirmer is asked about a dependency from another registry, with the
// registries that also have it; a refusal installs nothing.
func TestDependencyFromAnotherRegistryIsConfirmed(t *testing.T) {
	ownReg := depHelmRegistry("own", newDepHelmRepo(t, depChart{name: "unrelated", version: "1.0.0"}).URL)
	others := []Registry{
		depHelmRegistry("b", newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"}).URL),
		depHelmRegistry("c", newDepHelmRepo(t, depChart{name: "dep-d", version: "1.2.0"}).URL),
	}
	var asked []DependencySource
	refuse := ConfirmDependencySource(func(s DependencySource) (bool, error) {
		asked = append(asked, s)
		return false, nil
	})
	h, cli := depInstaller(t, &ownReg, others, refuse)

	err := h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"}))

	require.EqualError(t, err, "dependency dep-d from registry c was not confirmed")
	notInstalled(t, cli, "dep-d")
	require.Len(t, asked, 1)
	assert.Equal(t, DependencySource{Addon: "parent", Dependency: "dep-d", Version: "1.2.0", Registry: "c", OwnRegistry: "own", AlsoIn: []string{"b"}}, asked[0])
}

// A dependency from the own registry is not asked about.
func TestDependencyFromTheOwnRegistryIsNotConfirmed(t *testing.T) {
	ownReg := depHelmRegistry("own", newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"}).URL)
	other := depHelmRegistry("a-other", newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"}).URL)
	called := false
	h, cli := depInstaller(t, &ownReg, []Registry{other}, ConfirmDependencySource(func(DependencySource) (bool, error) {
		called = true
		return false, nil
	}))

	require.NoError(t, h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"})))
	registry, _ := depInstalledFrom(t, cli, "dep-d")
	assert.Equal(t, "own", registry)
	assert.False(t, called)
}

// An own Helm index that cannot be read stops the enable, as before; no other
// registry is asked.
func TestDependencyStopsWhenTheOwnIndexCannotBeRead(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	ownReg := depHelmRegistry("own", down.URL)
	other := depHelmRegistry("a-other", newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"}).URL)
	asked := false
	h, cli := depInstaller(t, &ownReg, []Registry{other}, ConfirmDependencySource(func(DependencySource) (bool, error) {
		asked = true
		return true, nil
	}))

	err := h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"}))

	require.ErrorContains(t, err, "failed to list addons in registry own")
	notInstalled(t, cli, "dep-d")
	assert.False(t, asked)
}

// The own registry listed, but asking it for the dependency failed: it is not
// known to lack it, so the confirmer is told, even when one registry has it.
func TestDependencyWhenTheOwnRegistryCannotBeAsked(t *testing.T) {
	listed := false
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/index.yaml" || listed {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		listed = true
		_, _ = w.Write([]byte("apiVersion: v1\nentries: {}\n"))
	}))
	t.Cleanup(own.Close)
	ownReg := depHelmRegistry("own", own.URL)
	other := depHelmRegistry("a-other", newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"}).URL)
	var asked []DependencySource
	h, cli := depInstaller(t, &ownReg, []Registry{other}, ConfirmDependencySource(func(s DependencySource) (bool, error) {
		asked = append(asked, s)
		return false, nil
	}))

	err := h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"}))

	require.EqualError(t, err, "dependency dep-d from registry a-other was not confirmed")
	notInstalled(t, cli, "dep-d")
	require.Len(t, asked, 1)
	assert.Empty(t, asked[0].AlsoIn)
	assert.Contains(t, asked[0].OwnRegistryUnread, "503")
}

// With no confirmer, as for VelaUX, a dependency the own registry could not be
// asked about is not installed from another registry. The reason given carries
// no credentials from the registry URL.
func TestDependencyWhenTheOwnRegistryCannotBeAskedAndNobodyConfirms(t *testing.T) {
	listed := false
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/index.yaml" || listed {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		listed = true
		_, _ = w.Write([]byte("apiVersion: v1\nentries: {}\n"))
	}))
	t.Cleanup(own.Close)
	ownReg := depHelmRegistry("own", strings.Replace(own.URL, "http://", "http://kit:PW-DEP@", 1))
	other := depHelmRegistry("a-other", newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"}).URL)
	h, cli := depInstaller(t, &ownReg, []Registry{other})

	err := h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"}))

	require.ErrorContains(t, err, "dependency dep-d of addon parent: registry own could not be asked whether it has it")
	assert.NotContains(t, err.Error(), "PW-DEP")
	assert.NotContains(t, err.Error(), "kit")
	notInstalled(t, cli, "dep-d")
}

// The own listing names the dependency with no version that parses, as an OCI
// catalog does for v-prefixed tags: its versions are asked for by name, and it
// is installed from the own registry.
func TestDependencyListedWithoutVersionsIsLookedUp(t *testing.T) {
	inner := newDepHelmRepo(t, depChart{name: "dep-d", version: "1.0.0"})
	listed := false
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/index.yaml" && !listed {
			listed = true
			_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  dep-d:\n  - name: dep-d\n    version: latest\n    urls: [dep-d-latest.tgz]\n"))
			return
		}
		resp, err := http.Get(inner.URL + req.URL.Path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(own.Close)
	ownReg := depHelmRegistry("own", own.URL)
	other := depHelmRegistry("a-other", newDepHelmRepo(t, depChart{name: "dep-d", version: "1.5.0"}).URL)
	h, cli := depInstaller(t, &ownReg, []Registry{other})

	require.NoError(t, h.installDependency(context.Background(), depParent(&Dependency{Name: "dep-d"})))

	registry, version := depInstalledFrom(t, cli, "dep-d")
	assert.Equal(t, "own", registry)
	assert.Equal(t, "1.0.0", version)
}
