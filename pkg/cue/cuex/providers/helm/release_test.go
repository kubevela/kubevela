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

package helm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	clientsetfake "k8s.io/client-go/kubernetes/fake"
)

// corruptingDriver wraps a real driver and replaces Get / Query results for a
// configured release name with a synthetic decode-style error, simulating the
// production case where .data.release on a helm release Secret has been
// mutated to invalid base64 / gzip / json bytes.
type corruptingDriver struct {
	driver.Driver
	corruptName string
}

func (c *corruptingDriver) Get(key string) (*release.Release, error) {
	if c.corruptName != "" && (key == c.corruptName || keyStartsWithRelease(key, c.corruptName)) {
		return nil, errors.New("invalid character '\\x00' looking for beginning of value")
	}
	return c.Driver.Get(key)
}

func (c *corruptingDriver) Query(labels map[string]string) ([]*release.Release, error) {
	if c.corruptName != "" && labels["name"] == c.corruptName {
		return nil, errors.New("invalid character '\\x00' looking for beginning of value")
	}
	return c.Driver.Query(labels)
}

func keyStartsWithRelease(key, releaseName string) bool {
	prefix := "sh.helm.release.v1." + releaseName + "."
	return len(key) >= len(prefix) && key[:len(prefix)] == prefix
}

// fakeActionConfig builds an action.Configuration backed by helm's printing
// fake KubeClient and an in-memory release storage driver. This lets us
// exercise installOrUpgradeChart without a real cluster.
func fakeActionConfig() *action.Configuration {
	return &action.Configuration{
		Releases:     storage.Init(driver.NewMemory()),
		KubeClient:   &kubefake.PrintingKubeClient{Out: io.Discard},
		Capabilities: chartutil.DefaultCapabilities,
		Log:          func(format string, v ...interface{}) {},
	}
}

// installProviderWithFake returns a fresh Provider whose two seams
// (actionConfigFactory and kubeClientFactory) are bound to the supplied
// fakes, so the dispatcher cannot reach the active cluster. Multiple test
// specs do not share storage state because each call constructs its own
// fake action.Configuration + clientset.
func installProviderWithFake(cfg *action.Configuration) *Provider {
	p := NewProviderWithConfig(nil)
	p.actionConfigFactory = func(context.Context, string) (*action.Configuration, error) { return cfg, nil }
	cs := clientsetfake.NewSimpleClientset()
	p.kubeClientFactory = func(context.Context) (kubernetes.Interface, error) { return cs, nil }
	return p
}

// minimalChart returns a tiny in-memory chart that helm SDK accepts.
func minimalChart(name, version string) *chart.Chart {
	return &chart.Chart{
		Metadata: &chart.Metadata{
			Name:       name,
			Version:    version,
			APIVersion: chart.APIVersionV2,
		},
		Templates: []*chart.File{
			{
				Name: "templates/cm.yaml",
				Data: []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}-cm
  namespace: {{ .Release.Namespace }}
data:
  key: value
`),
			},
		},
		Values: map[string]interface{}{},
	}
}

var _ = Describe("release", func() {

	Describe("computeReleaseFingerprint", func() {
		It("should be deterministic for same inputs", func() {
			ch := &chart.Chart{Metadata: &chart.Metadata{Version: "1.2.3"}}
			values := map[string]interface{}{"replicas": 2}

			fp1 := computeReleaseFingerprint(ch, values)
			fp2 := computeReleaseFingerprint(ch, values)
			Expect(fp1).To(Equal(fp2))
		})

		It("should differ for different values", func() {
			ch := &chart.Chart{Metadata: &chart.Metadata{Version: "1.2.3"}}
			fp1 := computeReleaseFingerprint(ch, map[string]interface{}{"replicas": 2})
			fp2 := computeReleaseFingerprint(ch, map[string]interface{}{"replicas": 3})
			Expect(fp1).ToNot(Equal(fp2))
		})

		It("should encode the chart version", func() {
			ch := &chart.Chart{Metadata: &chart.Metadata{Version: "1.2.3"}}
			fp := computeReleaseFingerprint(ch, map[string]interface{}{"replicas": 2})
			Expect(fp).To(ContainSubstring("1.2.3"))
		})

		It("should differ for different chart versions", func() {
			ch1 := &chart.Chart{Metadata: &chart.Metadata{Version: "1.0.0"}}
			ch2 := &chart.Chart{Metadata: &chart.Metadata{Version: "2.0.0"}}
			values := map[string]interface{}{"key": "val"}

			fp1 := computeReleaseFingerprint(ch1, values)
			fp2 := computeReleaseFingerprint(ch2, values)
			Expect(fp1).ToNot(Equal(fp2))
		})

		It("should handle nil chart metadata", func() {
			fp := computeReleaseFingerprint(nil, map[string]interface{}{"replicas": 2})
			Expect(fp).ToNot(BeEmpty())
		})

		It("should treat nil values and empty map as equivalent", func() {
			// Helm stores release.Config as nil when no values were supplied
			// at install time, but mergeValues returns an empty map for the
			// same logical input. Without normalising the two, the dedup
			// check at the call site would mis-fire on every reconcile and
			// trigger spurious helm upgrades for releases installed with
			// empty/optional valuesFrom sources.
			ch := &chart.Chart{Metadata: &chart.Metadata{Version: "1.2.3"}}
			fpNil := computeReleaseFingerprint(ch, nil)
			fpEmpty := computeReleaseFingerprint(ch, map[string]interface{}{})
			Expect(fpNil).To(Equal(fpEmpty))
		})
	})

	Describe("installOrUpgradeChart with fake action config", func() {
		const (
			relName = "rel"
			relNS   = "ns"
		)

		It("installs a fresh release when none exists", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			ch := minimalChart("c", "1.0.0")

			manifest, _, version, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS,
				map[string]interface{}{}, nil, nil)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(version).To(Equal(1))
			Expect(manifest).To(ContainSubstring("kind: ConfigMap"))

			// The cache MUST be populated after a successful install.
			cacheKey := releaseCacheKey(pkgmulticluster.Local, relNS, relName)
			Expect(p.releaseVersions[cacheKey]).To(Equal(1))
		})

		It("short-circuits when an existing release has a matching fingerprint", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			ch := minimalChart("c", "1.0.0")
			values := map[string]interface{}{"replicas": 2}

			velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}
			// First install creates the release.
			_, _, _, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())

			// Second call with the same chart+values must NOT bump the revision.
			_, _, v2, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v2).To(Equal(1), "fingerprint dedup should keep revision at 1")
		})

		It("upgrades when only the post-render template changes, then settles", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			ch := minimalChart("c", "1.0.0")
			values := map[string]interface{}{"replicas": 2}
			velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}

			withTemplate := func(tmpl string) *RenderOptionsParams {
				return &RenderOptionsParams{PostRender: &PostRenderParams{CUE: &CUEParams{Template: tmpl}}}
			}

			_, _, v1, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values,
				withTemplate(`patch: metadata: labels: a: "1"`), velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v1).To(Equal(1))

			// Chart and values are untouched, so the digest is the only signal.
			_, _, v2, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values,
				withTemplate(`patch: metadata: labels: a: "2"`), velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v2).To(Equal(2), "a template edit should trigger an upgrade")

			// And an unchanged template must not keep upgrading.
			_, _, v3, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values,
				withTemplate(`patch: metadata: labels: a: "2"`), velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v3).To(Equal(2), "an unchanged template should not bump the revision")
		})

		It("settles after post-rendering is removed instead of upgrading forever", func() {
			// Helm merges release labels on upgrade, so dropping the digest from
			// the label map would carry the stale one forward and every later
			// reconcile would see a mismatch and upgrade again. The upgrade path
			// asks Helm to delete the label instead.
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			ch := minimalChart("c", "1.0.0")
			values := map[string]interface{}{"replicas": 2}
			velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}

			_, _, v1, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values,
				&RenderOptionsParams{PostRender: &PostRenderParams{
					CUE: &CUEParams{Template: `patch: metadata: labels: a: "1"`},
				}}, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v1).To(Equal(1))

			// Post-rendering removed: one upgrade is correct and expected.
			_, _, v2, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v2).To(Equal(2), "removing post-rendering should trigger one upgrade")

			// Every reconcile after that must be a no-op.
			for i := 0; i < 3; i++ {
				_, _, vn, err := p.installOrUpgradeChart(
					context.Background(), ch, relName, relNS, values, nil, velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(vn).To(Equal(2), "reconcile %d upgraded again; the stale digest was not removed", i+1)
			}
		})

		It("does not upgrade for post-render settings that reach no renderer", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			ch := minimalChart("c", "1.0.0")
			values := map[string]interface{}{"replicas": 2}
			velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}

			_, _, v1, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v1).To(Equal(1))

			// A blank template renders nothing, so it must not count as a change.
			_, _, v2, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS, values,
				&RenderOptionsParams{PostRender: &PostRenderParams{
					CUE: &CUEParams{Template: "   \n"},
				}}, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v2).To(Equal(1), "a blank template should not bump the revision")
		})

		It("upgrades when the chart version changes", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}

			_, _, v1, err := p.installOrUpgradeChart(
				context.Background(), minimalChart("c", "1.0.0"), relName, relNS,
				map[string]interface{}{}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v1).To(Equal(1))

			_, _, v2, err := p.installOrUpgradeChart(
				context.Background(), minimalChart("c", "1.0.1"), relName, relNS,
				map[string]interface{}{}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v2).To(Equal(2))
		})

		It("upgrades when values change", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}
			ch := minimalChart("c", "1.0.0")

			_, _, v1, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS,
				map[string]interface{}{"replicas": 2}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v1).To(Equal(1))

			_, _, v2, err := p.installOrUpgradeChart(
				context.Background(), ch, relName, relNS,
				map[string]interface{}{"replicas": 3}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v2).To(Equal(2))
		})

		It("forces upgrade to adopt an existing release that lacks KubeVela labels", func() {
			cfg := fakeActionConfig()
			// Pre-seed the storage with a release that has no app.oam.dev/* labels.
			vanilla := &release.Release{
				Name:      relName,
				Namespace: relNS,
				Version:   1,
				Info:      &release.Info{Status: release.StatusDeployed},
				Chart:     minimalChart("c", "1.0.0"),
				Config:    map[string]interface{}{},
				// Labels is intentionally empty — simulates a vanilla helm install.
			}
			Expect(cfg.Releases.Create(vanilla)).To(Succeed())

			p := installProviderWithFake(cfg)
			velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}

			_, _, version, err := p.installOrUpgradeChart(
				context.Background(), minimalChart("c", "1.0.0"), relName, relNS,
				map[string]interface{}{}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(version).To(Equal(2), "adoption should force-upgrade the existing release")

			adopted, err := cfg.Releases.Get(relName, 2)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(adopted.Labels).To(HaveKeyWithValue("app.oam.dev/name", "app"))
			Expect(adopted.Labels).To(HaveKeyWithValue("app.oam.dev/namespace", relNS))
			Expect(adopted.Labels).To(HaveKeyWithValue("app.oam.dev/component", "comp"))
		})

		It("falls through to fresh install when Get returns a corruption-style error", func() {
			// Pins the dispatcher-layer half of the self-healing contract
			// validated end-to-end by "Helmchart Self-Healing / should
			// recover from corrupted Helm release secret" in
			// test/e2e-test/helmchart_test.go: when helm's storage driver
			// returns a non-NotFound error (the release Secret's
			// .data.release has been mutated to garbage and helm cannot
			// decode it), the dispatcher MUST clear the in-memory cache and
			// fall through to freshInstall rather than surfacing the error.
			//
			// The corruptingDriver layered on the in-memory storage returns
			// a synthetic decode error for every Get/Query targeting this
			// release name, forcing the dispatcher down the recovery branch.
			// The end-to-end recovery loop (cleanup the corrupted Secret via
			// the kube clientset and retry install) requires storage and
			// secrets to be backed by the same Kubernetes API, which the
			// fake setup here intentionally does not bridge — that path is
			// the e2e test's job. The two gates together cover the contract.
			cfg := &action.Configuration{
				Releases:     storage.Init(&corruptingDriver{Driver: driver.NewMemory(), corruptName: relName}),
				KubeClient:   &kubefake.PrintingKubeClient{Out: io.Discard},
				Capabilities: chartutil.DefaultCapabilities,
				Log:          func(format string, v ...interface{}) {},
			}
			p := installProviderWithFake(cfg)

			// Pre-seed the in-memory cache with a fingerprint long enough
			// that the dispatcher's truncation-safe log path runs cleanly.
			cacheKey := releaseCacheKey(pkgmulticluster.Local, relNS, relName)
			p.releaseMu.Lock()
			p.releaseFingerprints[cacheKey] = "stale|0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			p.releaseManifests[cacheKey] = "stale-manifest"
			p.releaseVersions[cacheKey] = 999
			p.releaseMu.Unlock()

			_, _, _, err := p.installOrUpgradeChart(
				context.Background(), minimalChart("c", "1.0.0"), relName, relNS,
				map[string]interface{}{}, nil, nil)

			Expect(err).ShouldNot(HaveOccurred(), "dispatcher MUST swallow the corruption error and recover")

			// The fall-through must have cleared the stale fingerprint. The
			// fresh install then repopulates with the new fingerprint, so
			// the assertion is on the value, not on presence.
			p.releaseMu.Lock()
			fp := p.releaseFingerprints[cacheKey]
			p.releaseMu.Unlock()
			Expect(fp).NotTo(HavePrefix("stale|"), "stale fingerprint must be replaced by the fresh install's fingerprint")
			Expect(fp).NotTo(BeEmpty(), "fresh install must repopulate the cache")
		})

		It("honors publishVersion pin when chart version and pin label match", func() {
			cfg := fakeActionConfig()
			pinValue := "v42"
			pinned := &release.Release{
				Name:      relName,
				Namespace: relNS,
				Version:   1,
				Info:      &release.Info{Status: release.StatusDeployed, Notes: "pinned"},
				Chart:     minimalChart("c", "1.0.0"),
				Config:    map[string]interface{}{"replicas": 7},
				Manifest:  "pinned-manifest",
				Labels: map[string]string{
					"app.oam.dev/name":           "app",
					"app.oam.dev/namespace":      relNS,
					"app.oam.dev/component":      "comp",
					"app.oam.dev/publishVersion": pinValue,
				},
			}
			Expect(cfg.Releases.Create(pinned)).To(Succeed())

			p := installProviderWithFake(cfg)
			velaCtx := &ContextParams{
				AppName: "app", AppNamespace: relNS, Name: "comp",
				PublishVersion: pinValue,
			}

			// Submit a different values map; pin must hold so revision stays at 1.
			manifest, _, version, err := p.installOrUpgradeChart(
				context.Background(), minimalChart("c", "1.0.0"), relName, relNS,
				map[string]interface{}{"replicas": 99}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(version).To(Equal(1), "pin must suppress the upgrade")
			Expect(manifest).To(Equal("pinned-manifest"))
		})

		Context("with a kustomize post-render", func() {
			cmLabel := func(value string) *RenderOptionsParams {
				return &RenderOptionsParams{PostRender: &PostRenderParams{Kustomize: &KustomizeParams{
					PatchesStrategicMerge: []interface{}{map[string]interface{}{
						"apiVersion": "v1",
						"kind":       "ConfigMap",
						"metadata": map[string]interface{}{
							"name":      relName + "-cm",
							"namespace": relNS,
							"labels":    map[string]interface{}{"patched": value},
						},
					}},
				}}}
			}
			velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}
			ch := minimalChart("c", "1.0.0")
			values := map[string]interface{}{}

			It("re-applies the post-render after a helm upgrade from outside KubeVela", func() {
				cfg := fakeActionConfig()
				p := installProviderWithFake(cfg)
				manifest, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("a"), velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(manifest).To(ContainSubstring("patched: a"))

				By("Upgrading with the same values and no post-renderer, as `helm upgrade` from the CLI does")
				external := action.NewUpgrade(cfg)
				external.Namespace = relNS
				rel, err := external.Run(relName, ch, values)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(rel.Manifest).NotTo(ContainSubstring("patched:"))
				Expect(rel.Labels).To(HaveKey(postRenderHashLabel), "Helm carries the hash label forward")

				manifest, _, v3, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("a"), velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v3).To(Equal(3), "the release KubeVela did not render must be upgraded")
				Expect(manifest).To(ContainSubstring("patched: a"))

				_, _, v4, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("a"), velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v4).To(Equal(3), "and then it settles")
			})

			It("re-applies the post-render for a pinned release with its pinned values", func() {
				cfg := fakeActionConfig()
				p := installProviderWithFake(cfg)
				pinned := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp", PublishVersion: "v1"}
				pinnedValues := map[string]interface{}{"pinned": "yes"}
				_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, pinnedValues, cmLabel("a"), pinned)
				Expect(err).ShouldNot(HaveOccurred())

				external := action.NewUpgrade(cfg)
				external.Namespace = relNS
				external.ReuseValues = true
				_, err = external.Run(relName, ch, nil)
				Expect(err).ShouldNot(HaveOccurred())

				By("Reconciling with values that drifted, which the pin must keep out")
				manifest, _, v, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, map[string]interface{}{"pinned": "no"}, cmLabel("a"), pinned)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v).To(Equal(3))
				Expect(manifest).To(ContainSubstring("patched: a"))
				rel, err := cfg.Releases.Last(relName)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(rel.Config).To(HaveKeyWithValue("pinned", "yes"), "the pinned values are kept")
			})

			It("keeps subchart resources when it re-applies the post-render for a pinned release", func() {
				cfg := fakeActionConfig()
				p := installProviderWithFake(cfg)
				parent := minimalChart("c", "1.0.0")
				sub := minimalChart("sub", "0.1.0")
				sub.Templates = []*chart.File{{Name: "templates/sub.yaml", Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: from-subchart\n")}}
				parent.AddDependency(sub)
				pinned := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp", PublishVersion: "v1"}

				manifest, _, _, err := p.installOrUpgradeChart(context.Background(), parent, relName, relNS, values, cmLabel("a"), pinned)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(manifest).To(ContainSubstring("name: from-subchart"))

				external := action.NewUpgrade(cfg)
				external.Namespace = relNS
				_, err = external.Run(relName, parent, values)
				Expect(err).ShouldNot(HaveOccurred())

				By("Storing the release as JSON, as the Secret driver does, which drops subcharts")
				last, err := cfg.Releases.Last(relName)
				Expect(err).ShouldNot(HaveOccurred())
				raw, err := json.Marshal(last)
				Expect(err).ShouldNot(HaveOccurred())
				stored := &release.Release{}
				Expect(json.Unmarshal(raw, stored)).To(Succeed())
				// The Secret driver keeps labels in the Secret's metadata, not in the JSON.
				stored.Labels = last.Labels
				Expect(stored.Chart.Dependencies()).To(BeEmpty())
				Expect(cfg.Releases.Update(stored)).To(Succeed())

				manifest, _, _, err = p.installOrUpgradeChart(context.Background(), parent, relName, relNS, values, cmLabel("a"), pinned)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(manifest).To(ContainSubstring("patched: a"))
				Expect(manifest).To(ContainSubstring("name: from-subchart"), "the subchart's resources are not pruned")
			})

			It("leaves a release without post-render alone after an outside helm upgrade", func() {
				cfg := fakeActionConfig()
				p := installProviderWithFake(cfg)
				_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, nil, velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				external := action.NewUpgrade(cfg)
				external.Namespace = relNS
				_, err = external.Run(relName, ch, values)
				Expect(err).ShouldNot(HaveOccurred())
				_, _, v, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, nil, velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v).To(Equal(2), "same chart and values render the same, so there is nothing to restore")
			})

			It("records the post-render hash without a KubeVela context", func() {
				cfg := fakeActionConfig()
				p := installProviderWithFake(cfg)
				_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("a"), nil)
				Expect(err).ShouldNot(HaveOccurred())
				rel, err := cfg.Releases.Get(relName, 1)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(rel.Labels).To(HaveKey(postRenderHashLabel))
			})

			It("upgrades when only the post-render changes", func() {
				p := installProviderWithFake(fakeActionConfig())
				_, _, v1, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("a"), velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v1).To(Equal(1))

				manifest, _, v2, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("b"), velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v2).To(Equal(2), "a post-render change must trigger an upgrade")
				Expect(manifest).To(ContainSubstring("patched: b"))
			})

			It("does not upgrade when the post-render is unchanged", func() {
				p := installProviderWithFake(fakeActionConfig())
				_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("a"), velaCtx)
				Expect(err).ShouldNot(HaveOccurred())

				_, _, v2, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("a"), velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v2).To(Equal(1))
			})

			It("upgrades and clears the hash label when the post-render is removed", func() {
				cfg := fakeActionConfig()
				p := installProviderWithFake(cfg)
				_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, cmLabel("a"), velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				first, err := cfg.Releases.Get(relName, 1)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(first.Labels).To(HaveKey(postRenderHashLabel))

				manifest, _, v2, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, nil, velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v2).To(Equal(2))
				Expect(manifest).NotTo(ContainSubstring("patched:"))
				second, err := cfg.Releases.Get(relName, 2)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(second.Labels).NotTo(HaveKey(postRenderHashLabel))

				// And it settles: the next reconcile is a no-op.
				_, _, v3, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, values, nil, velaCtx)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(v3).To(Equal(2))
			})
		})
	})

	Describe("installOrUpgradeChart after a failed upgrade", func() {
		const (
			relName = "rel"
			relNS   = "ns"
		)
		velaCtx := &ContextParams{AppName: "app", AppNamespace: relNS, Name: "comp"}
		ch := minimalChart("c", "1.0.0")
		bad := map[string]interface{}{"replicas": 99}

		// failingUpgrade installs a release, then makes every update fail and
		// attempts one upgrade with bad values, leaving revision 2 failed.
		failingUpgrade := func() (*action.Configuration, *Provider) {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, map[string]interface{}{}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			cfg.KubeClient = &kubefake.FailingKubeClient{
				PrintingKubeClient: kubefake.PrintingKubeClient{Out: io.Discard},
				UpdateError:        errors.New("the API server rejected it"),
			}
			_, _, _, err = p.installOrUpgradeChart(context.Background(), ch, relName, relNS, bad, nil, velaCtx)
			Expect(err).Should(HaveOccurred())
			last, err := cfg.Releases.Last(relName)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(last.Version).To(Equal(2))
			Expect(last.Info.Status).To(Equal(release.StatusFailed))
			return cfg, p
		}
		ageLast := func(cfg *action.Configuration, by time.Duration) {
			last, err := cfg.Releases.Last(relName)
			Expect(err).ShouldNot(HaveOccurred())
			last.Info.LastDeployed = last.Info.LastDeployed.Add(-by)
			Expect(cfg.Releases.Update(last)).To(Succeed())
		}
		lastVersion := func(cfg *action.Configuration) int {
			last, err := cfg.Releases.Last(relName)
			Expect(err).ShouldNot(HaveOccurred())
			return last.Version
		}

		It("does not retry the same inputs right away, and says why", func() {
			cfg, p := failingUpgrade()
			for i := 0; i < 3; i++ {
				_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, bad, nil, velaCtx)
				Expect(err).To(MatchError(And(ContainSubstring("the API server rejected it"), ContainSubstring("retrying in"))))
			}
			Expect(lastVersion(cfg)).To(Equal(2), "no new failed revision per reconcile")
		})

		It("retries once the backoff has passed, and backs off longer after each failure", func() {
			cfg, p := failingUpgrade()
			ageLast(cfg, failedUpgradeRetryBase+time.Second)
			_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, bad, nil, velaCtx)
			Expect(err).To(MatchError(ContainSubstring("the API server rejected it")))
			Expect(lastVersion(cfg)).To(Equal(3), "retried")

			By("The second failure doubles the wait")
			ageLast(cfg, failedUpgradeRetryBase+time.Second)
			_, _, _, err = p.installOrUpgradeChart(context.Background(), ch, relName, relNS, bad, nil, velaCtx)
			Expect(err).To(MatchError(ContainSubstring("retrying in 14s")), "30s after the second failure, 16s of it gone")
			Expect(lastVersion(cfg)).To(Equal(3))
		})

		It("retries right away for a different chart with the same version", func() {
			cfg, p := failingUpgrade()
			cfg.KubeClient = &kubefake.PrintingKubeClient{Out: io.Discard}
			_, _, v, err := p.installOrUpgradeChart(context.Background(), minimalChart("other", "1.0.0"), relName, relNS, bad, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v).To(Equal(3))
		})

		It("keeps credentials out of the retry error", func() {
			cfg, p := failingUpgrade()
			last, err := cfg.Releases.Last(relName)
			Expect(err).ShouldNot(HaveOccurred())
			last.Info.Description = `Upgrade "rel" failed: Get "https://ci:s3cret@charts.example.com/x?token=abc123": refused`
			Expect(cfg.Releases.Update(last)).To(Succeed())
			_, _, _, err = p.installOrUpgradeChart(context.Background(), ch, relName, relNS, bad, nil, velaCtx)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).NotTo(ContainSubstring("s3cret"))
			Expect(err.Error()).NotTo(ContainSubstring("abc123"))
		})

		It("retries right away when the inputs change", func() {
			cfg, p := failingUpgrade()
			cfg.KubeClient = &kubefake.PrintingKubeClient{Out: io.Discard}
			_, _, v, err := p.installOrUpgradeChart(context.Background(), ch, relName, relNS, map[string]interface{}{"replicas": 2}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v).To(Equal(3))
		})
	})

	Describe("installOrUpgradeChart ownership", func() {
		const (
			relName = "redis"
			relNS   = "ns"
		)

		// seedOwned stores a deployed release labelled as owned by app/component, with its
		// release Secret in the fake clientset, as a KubeVela install leaves them.
		seedOwned := func(cfg *action.Configuration, p *Provider, app, appNS, comp string) {
			labels := map[string]string{
				"app.oam.dev/name":      app,
				"app.oam.dev/namespace": appNS,
				"app.oam.dev/component": comp,
			}
			Expect(cfg.Releases.Create(&release.Release{
				Name: relName, Namespace: relNS, Version: 1,
				Info:   &release.Info{Status: release.StatusDeployed},
				Chart:  minimalChart("c", "1.0.0"),
				Config: map[string]interface{}{"owner": app},
				Labels: labels,
			})).To(Succeed())
			cs, err := p.kubeClientFactory(context.Background())
			Expect(err).ShouldNot(HaveOccurred())
			secretLabels := map[string]string{"owner": "helm", "name": relName}
			for k, v := range labels {
				secretLabels[k] = v
			}
			_, err = cs.CoreV1().Secrets(relNS).Create(context.Background(), &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "sh.helm.release.v1." + relName + ".v1", Namespace: relNS, Labels: secretLabels},
			}, metav1.CreateOptions{})
			Expect(err).ShouldNot(HaveOccurred())
		}

		It("refuses a release another existing Application owns, naming the owner", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			p.ownerAppExists = func(_ context.Context, ns, name string) (bool, error) {
				return ns == "team-a" && name == "shop", nil
			}
			seedOwned(cfg, p, "shop", "team-a", "redis")

			velaCtx := &ContextParams{AppName: "blog", AppNamespace: relNS, Name: "redis"}
			_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), relName, relNS,
				map[string]interface{}{"owner": "blog"}, nil, velaCtx)
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("team-a/shop"))
			Expect(err.Error()).To(ContainSubstring("release.name"))

			last, err := cfg.Releases.Last(relName)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(last.Version).To(Equal(1), "the other app's release must not be upgraded")
		})

		It("refuses a release owned by another component of the same Application", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			p.ownerAppExists = func(context.Context, string, string) (bool, error) { return true, nil }
			seedOwned(cfg, p, "shop", relNS, "cache")

			velaCtx := &ContextParams{AppName: "shop", AppNamespace: relNS, Name: "redis"}
			_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), relName, relNS,
				map[string]interface{}{}, nil, velaCtx)
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("component cache"))
		})

		It("adopts a release whose owning Application no longer exists, relabelling its Secrets", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			p.ownerAppExists = func(context.Context, string, string) (bool, error) { return false, nil }
			seedOwned(cfg, p, "shop", "elsewhere", "redis")

			velaCtx := &ContextParams{AppName: "shop", AppNamespace: relNS, Name: "redis"}
			_, _, version, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), relName, relNS,
				map[string]interface{}{}, nil, velaCtx)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(version).To(Equal(2))

			cs, _ := p.kubeClientFactory(context.Background())
			s, err := cs.CoreV1().Secrets(relNS).Get(context.Background(), "sh.helm.release.v1."+relName+".v1", metav1.GetOptions{})
			Expect(err).ShouldNot(HaveOccurred())
			Expect(s.Labels).To(HaveKeyWithValue("app.oam.dev/namespace", relNS))
		})

		It("surfaces an error looking up the owning Application instead of adopting", func() {
			cfg := fakeActionConfig()
			p := installProviderWithFake(cfg)
			p.ownerAppExists = func(context.Context, string, string) (bool, error) { return false, errors.New("forbidden") }
			seedOwned(cfg, p, "shop", "team-a", "redis")

			velaCtx := &ContextParams{AppName: "blog", AppNamespace: relNS, Name: "redis"}
			_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), relName, relNS,
				map[string]interface{}{}, nil, velaCtx)
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("forbidden"))
		})
	})

})
