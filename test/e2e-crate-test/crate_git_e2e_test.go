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

package controllers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/go-git/go-billy/v5/memfs"
	billyutil "github.com/go-git/go-billy/v5/util"
	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	regcomponent "github.com/oam-dev/kubevela/pkg/registry/component"
)

const (
	// crateE2EGitURLEnv overrides the git server's base URL
	// (http://<host>:<port>), for where a node's InternalIP is not routable
	// from this test process, as crateE2ERegistryURLEnv does for the OCI
	// registry. The URL must reach the server from the controller's pod too.
	crateE2EGitURLEnv = "CRATE_E2E_GIT_URL"

	gitServerName       = "git-server"
	gitRegistryName     = "git-e2e"
	gitSoloRegistryName = "git-e2e-solo"
	// gitCratesDir is the directory of the crates repository holding a
	// directory per package.
	gitCratesDir = "crates"

	gitWidgetCrate = "git-widget"
	gitKitCrate    = "git-kit"
	gitSoloCrate   = "git-solo"
	gitDefsModule  = "git-defs"
)

// The crate trees the git specs tag. Each crate's _crate.cue is written as it
// is tagged, so one tree serves every crate name and version.
const (
	gitWidgetTree = "testdata/crate/git/widget"
	gitKitTree    = "testdata/crate/git/kit"
	gitDefsTree   = "testdata/crate/git/defs"
)

var _ = Describe("Crate from a git registry", Serial, Ordered, func() {
	var (
		ctx      context.Context
		repoRoot string
		ns       string
		gitBase  string
		// tagged is the commit each pushed tag names.
		tagged map[string]string
	)

	BeforeAll(func() {
		ctx = context.Background()
		repoRoot = cratePublishRepoRoot()
		tagged = map[string]string{}

		By("bringing up the in-cluster git server")
		ns = randomNamespaceName("crate-git")
		namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
		Expect(k8sClient.Create(ctx, namespace)).Should(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, namespace, client.PropagationPolicy(metav1.DeletePropagationForeground)))).Should(Succeed())
		})
		Expect(createGitServer(ctx, k8sClient, ns)).Should(Succeed())
		waitForDeploymentAvailable(ctx, ns, gitServerName)
		gitBase = crateE2EGitBase(ctx, ns)
		waitForGitRepoReachable(gitRepoURL(gitBase, "crates"))
	})

	AfterAll(func() {
		for _, crate := range []string{gitWidgetCrate, gitKitCrate, gitSoloCrate} {
			_ = k8sClient.Delete(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "crate-" + crate + "-deploy", Namespace: ns}})
		}
		Eventually(func(g Gomega) {
			for _, crate := range []string{gitWidgetCrate, gitKitCrate, gitSoloCrate} {
				err := k8sClient.Get(ctx, k8stypes.NamespacedName{Name: "crate-" + crate, Namespace: veltypes.DefaultKubeVelaNS}, &v1beta1.Application{})
				g.Expect(k8serrors.IsNotFound(err)).Should(BeTrue(), "crate-%s must be gone before its namespace is", crate)
			}
		}, 90*time.Second, 3*time.Second).Should(Succeed())
		_, _ = runVelaCommand(repoRoot, "crate", "registry", "delete", gitRegistryName)
		_, _ = runVelaCommand(repoRoot, "crate", "registry", "delete", gitSoloRegistryName)
	})

	It("publishes crates and a module by tagging <name>-<version>, and a one-crate repository by v<version>", func() {
		crates := newGitFixtureRepo()
		for _, v := range []string{"1.0.0", "1.0.3", "1.1.0"} {
			// 1.0.3 is an annotated tag, which names a tag object, not the commit.
			crates.publish(path.Join(gitCratesDir, gitWidgetCrate), crateTree(gitWidgetTree, gitWidgetCrate, v), gitWidgetCrate+"-"+v, v == "1.0.3")
		}
		for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
			crates.publish(path.Join(gitCratesDir, gitDefsModule), fixtureTree(gitDefsTree), gitDefsModule+"-"+v, false)
		}
		crates.publish(path.Join(gitCratesDir, gitKitCrate), crateTree(gitKitTree, gitKitCrate, "1.0.0"), gitKitCrate+"-1.0.0", false)
		Expect(crates.push(ctx, gitRepoURL(gitBase, "crates"))).Should(Succeed())

		solo := newGitFixtureRepo()
		for _, v := range []string{"1.0.0", "1.1.0"} {
			solo.publish("", crateTree(gitWidgetTree, gitSoloCrate, v), "v"+v, false)
		}
		Expect(solo.push(ctx, gitRepoURL(gitBase, "solo"))).Should(Succeed())
		for tag, commit := range crates.tags {
			tagged["crates/"+tag] = commit
		}
		for tag, commit := range solo.tags {
			tagged["solo/"+tag] = commit
		}

		By("listing the tags back through the registry's own reader")
		versions, err := regcomponent.ListGitPackageVersions(ctx, &regcomponent.GitAddonSource{URL: gitRepoURL(gitBase, "crates")}, gitWidgetCrate)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(versions).Should(ConsistOf("1.0.0", "1.0.3", "1.1.0"))
		versions, err = regcomponent.ListGitPackageVersions(ctx, &regcomponent.GitAddonSource{URL: gitRepoURL(gitBase, "solo"), TagFormat: regcomponent.GitTagVersion}, gitSoloCrate)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(versions).Should(ConsistOf("1.0.0", "1.1.0"))
	})

	It("adds the repositories with vela crate registry add --git", func() {
		runVelaCommandSucceed(repoRoot, "crate", "registry", "add", gitRegistryName,
			"--git", gitRepoURL(gitBase, "crates"), "--path", gitCratesDir)
		runVelaCommandSucceed(repoRoot, "crate", "registry", "add", gitSoloRegistryName,
			"--git", gitRepoURL(gitBase, "solo"), "--tag-format", regcomponent.GitTagVersion)

		reg, err := pkgcrate.NewStore(k8sClient).GetRegistry(ctx, gitRegistryName)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(reg.Git).ShouldNot(BeNil())
		Expect(reg.Git.URL).Should(Equal(gitRepoURL(gitBase, "crates")))
		Expect(reg.Git.Path).Should(Equal(gitCratesDir))
		Expect(reg.Git.TagFormat).Should(BeEmpty(), "the default tag format is stored empty")

		out := runVelaCommandSucceed(repoRoot, "crate", "registry", "list")
		Expect(out).Should(ContainSubstring(gitRegistryName))
		Expect(out).Should(ContainSubstring(gitSoloRegistryName))
	})

	It("installs an exact version, recording the tag's commit as the revision", func() {
		deployGitCrate(ctx, repoRoot, ns, gitWidgetCrate, gitRegistryName, "1.0.0")
		source := waitCrateSource(ctx, gitWidgetCrate, "1.0.0")
		Expect(source).Should(Equal(pkgcrate.Source{
			Name: gitWidgetCrate, Version: "1.0.0", Registry: gitRegistryName,
			Revision: tagged["crates/"+gitWidgetCrate+"-1.0.0"],
		}))
		Expect(crateDefinition(ctx, ns, gitWidgetCrate+"-v1-widget").Spec.Crate).Should(Equal(gitWidgetCrate))
	})

	It("installs by a range, choosing the highest tag it matches", func() {
		deployGitCrate(ctx, repoRoot, ns, gitWidgetCrate, gitRegistryName, "~1.0.0")
		source := waitCrateSource(ctx, gitWidgetCrate, "1.0.3")
		// 1.0.3's tag is annotated: the revision is the commit it peels to.
		Expect(source).Should(Equal(pkgcrate.Source{
			Name: gitWidgetCrate, Version: "1.0.3", Range: "~1.0.0", Registry: gitRegistryName,
			Revision: tagged["crates/"+gitWidgetCrate+"-1.0.3"],
		}))
	})

	It("installs a crate from the root of a v<version> one-crate repository", func() {
		deployGitCrate(ctx, repoRoot, ns, gitSoloCrate, gitSoloRegistryName, "1.0.0")
		source := waitCrateSource(ctx, gitSoloCrate, "1.0.0")
		Expect(source).Should(Equal(pkgcrate.Source{
			Name: gitSoloCrate, Version: "1.0.0", Registry: gitSoloRegistryName,
			Revision: tagged["solo/v1.0.0"],
		}))
		Expect(crateDefinition(ctx, ns, gitSoloCrate+"-v1-widget").Spec.Crate).Should(Equal(gitSoloCrate))
	})

	It("installs a line's definition module, fetched from the git registry by range", func() {
		deployGitCrate(ctx, repoRoot, ns, gitKitCrate, gitRegistryName, "1.0.0")
		waitCrateSource(ctx, gitKitCrate, "1.0.0")

		owned := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: "crate-" + gitKitCrate, Namespace: veltypes.DefaultKubeVelaNS}, owned)).Should(Succeed())
		annotation := owned.Annotations[veltypes.AnnoDefinitionCrateSources]
		var sources map[string]pkgcrate.Source
		Expect(json.Unmarshal([]byte(annotation), &sources)).Should(Succeed(), annotation)
		Expect(sources).Should(Equal(map[string]pkgcrate.Source{"v1": {
			Name: gitDefsModule, Version: "1.1.0", Range: "^1.0.0",
			Revision: tagged["crates/"+gitDefsModule+"-1.1.0"],
		}}))

		def := crateDefinition(ctx, ns, gitKitCrate+"-v1-kitweb")
		Expect(def.Spec.Crate).Should(Equal(gitKitCrate))
		Expect(def.Spec.APIVersion).Should(Equal("v1"))
	})
})

// deployGitCrate installs crate at version from registry into namespace with
// vela crate deploy, which reads the crate itself before the controller does.
func deployGitCrate(ctx context.Context, repoRoot, namespace, crate, registry, version string) {
	deployCtx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	out, err := runVelaCommandContext(deployCtx, repoRoot, "crate", "deploy", crate,
		"--registry", registry, "--version", version, "-n", namespace)
	Expect(err).Should(Succeed(), "vela crate deploy failed\noutput:\n%s", out)
}

// waitCrateSource waits for crate's owned Application to install version with
// every tier healthy, and returns where it records the crate was read.
func waitCrateSource(ctx context.Context, crate, version string) pkgcrate.Source {
	var source pkgcrate.Source
	Eventually(func(g Gomega) {
		var owned v1beta1.Application
		g.Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: "crate-" + crate, Namespace: veltypes.DefaultKubeVelaNS}, &owned)).Should(Succeed())
		g.Expect(owned.Annotations).Should(HaveKeyWithValue(veltypes.AnnoDefinitionCrateVersion, version))
		g.Expect(owned.Status.Services).ShouldNot(BeEmpty())
		for _, svc := range owned.Status.Services {
			g.Expect(svc.Healthy).Should(BeTrue(), "tier %q: %s", svc.Name, svc.Message)
		}
		annotation := owned.Annotations[veltypes.AnnoDefinitionCrateSource]
		g.Expect(json.Unmarshal([]byte(annotation), &source)).Should(Succeed(), annotation)
	}, 2*time.Minute, 2*time.Second).Should(Succeed())
	return source
}

// crateDefinition waits for the ComponentDefinition name in namespace.
func crateDefinition(ctx context.Context, namespace, name string) *v1beta1.ComponentDefinition {
	def := &v1beta1.ComponentDefinition{}
	Eventually(func() error {
		return k8sClient.Get(ctx, k8stypes.NamespacedName{Name: name, Namespace: namespace}, def)
	}, 60*time.Second, 2*time.Second).Should(Succeed())
	return def
}

// crateE2EGitBase is the git server's base URL, which both this test process
// and the controller reach: CRATE_E2E_GIT_URL when set, otherwise a node's
// InternalIP and the Service's NodePort, as crateE2ERegistryURL derives the
// OCI registry's.
func crateE2EGitBase(ctx context.Context, namespace string) string {
	if v := os.Getenv(crateE2EGitURLEnv); v != "" {
		return v
	}
	port, err := serviceNodePort(ctx, k8sClient, namespace, gitServerName)
	Expect(err).ShouldNot(HaveOccurred())
	return fmt.Sprintf("http://%s:%d", nodeInternalIP(ctx, crateE2EGitURLEnv), port)
}

// gitRepoURL is the URL the git server serves repository name at.
func gitRepoURL(base, name string) string {
	return base + "/git/" + name + ".git"
}

// waitForGitRepoReachable polls the repository's reference advertisement
// until the server answers it.
func waitForGitRepoReachable(repoURL string) {
	Eventually(func() error {
		resp, err := http.Get(repoURL + "/info/refs?service=git-upload-pack")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("unexpected status %s", resp.Status)
		}
		return nil
	}, 30*time.Second, time.Second).Should(Succeed(), "git server at %s is not answering", repoURL)
}

// fixtureTree reads every file under dir, keyed by its slash path relative to
// dir.
func fixtureTree(dir string) map[string]string {
	files := map[string]string{}
	Expect(filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = string(b)
		return nil
	})).Should(Succeed())
	return files
}

// crateTree is the crate tree under dir, as crate name at version.
func crateTree(dir, name, version string) map[string]string {
	files := fixtureTree(dir)
	files["_crate.cue"] = fmt.Sprintf("crate:   %q\nversion: %q\n", name, version)
	return files
}

// gitFixtureRepo builds a repository in memory and pushes it to the git
// server, as a publisher tags a crate registry.
type gitFixtureRepo struct {
	repo *git.Repository
	// tags is the commit each tag names, peeled for an annotated tag.
	tags map[string]string
}

func newGitFixtureRepo() *gitFixtureRepo {
	repo, err := git.Init(memory.NewStorage(), memfs.New())
	Expect(err).ShouldNot(HaveOccurred())
	return &gitFixtureRepo{repo: repo, tags: map[string]string{}}
}

// publish replaces dir with files in a new commit and tags it as tag.
func (r *gitFixtureRepo) publish(dir string, files map[string]string, tag string, annotated bool) {
	wt, err := r.repo.Worktree()
	Expect(err).ShouldNot(HaveOccurred())
	if dir != "" {
		Expect(billyutil.RemoveAll(wt.Filesystem, dir)).Should(Succeed())
	}
	for name, content := range files {
		Expect(billyutil.WriteFile(wt.Filesystem, path.Join(dir, name), []byte(content), 0o644)).Should(Succeed())
	}
	Expect(wt.AddWithOptions(&git.AddOptions{All: true})).Should(Succeed())
	signature := &object.Signature{Name: "e2e", Email: "e2e@kubevela.io", When: time.Now()}
	commit, err := wt.Commit("publish "+tag, &git.CommitOptions{AllowEmptyCommits: true, Author: signature})
	Expect(err).ShouldNot(HaveOccurred())
	var opts *git.CreateTagOptions
	if annotated {
		opts = &git.CreateTagOptions{Message: tag, Tagger: signature}
	}
	_, err = r.repo.CreateTag(tag, commit, opts)
	Expect(err).ShouldNot(HaveOccurred())
	r.tags[tag] = commit.String()
}

// push sends every branch and tag to url.
func (r *gitFixtureRepo) push(ctx context.Context, url string) error {
	remote, err := r.repo.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{url}})
	if err != nil {
		return err
	}
	err = remote.PushContext(ctx, &git.PushOptions{RefSpecs: []gitconfig.RefSpec{
		"refs/heads/*:refs/heads/*", "refs/tags/*:refs/tags/*",
	}})
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}
