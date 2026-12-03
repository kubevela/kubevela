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
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/go-github/v32/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gitlab "gitlab.com/gitlab-org/api/client-go"

	"github.com/oam-dev/kubevela/pkg/registry/component"
	"github.com/oam-dev/kubevela/pkg/utils"
)

// githubTags answers GitHub's tag listing in two pages.
func githubTags(rw http.ResponseWriter, req *http.Request, base string) {
	page := req.URL.Query().Get("page")
	var tags []*github.RepositoryTag
	if page == "" || page == "1" {
		rw.Header().Set("Link", fmt.Sprintf(`<%s?page=2>; rel="next"`, base))
		tags = []*github.RepositoryTag{{Name: String("widget-1.0.0"), Commit: &github.Commit{SHA: String("c1")}}}
	} else {
		tags = []*github.RepositoryTag{{Name: String("widget-1.1.0"), Commit: &github.Commit{SHA: String("c2")}}}
	}
	res, _ := json.Marshal(tags)
	_, _ = rw.Write(res)
}

func TestGitHubReaderListsTags(t *testing.T) {
	client, mux, teardown := setup()
	defer teardown()
	mux.HandleFunc("/repos/o/r/tags", func(rw http.ResponseWriter, req *http.Request) {
		githubTags(rw, req, client.BaseURL.String()+"repos/o/r/tags")
	})
	r := &gitReader{h: &gitHelper{Client: client, Meta: &utils.Content{GithubContent: utils.GithubContent{Owner: "o", Repo: "r"}}}}

	var lister component.TagLister = r
	tags, err := lister.ListTags(context.Background())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"widget-1.0.0": "c1", "widget-1.1.0": "c2"}, tags)
}

func TestGitHubReaderListsOnePackage(t *testing.T) {
	client, mux, teardown := setup()
	defer teardown()
	mux.HandleFunc("/repos/o/r/contents/", func(rw http.ResponseWriter, req *http.Request) {
		var res []byte
		switch req.URL.Path {
		case "/repos/o/r/contents/crates/widget":
			assert.Equal(t, "widget-1.0.0", req.URL.Query().Get("ref"))
			res, _ = json.Marshal([]*github.RepositoryContent{
				{Type: String("file"), Name: String("_crate.cue"), Path: String("crates/widget/_crate.cue")},
				{Type: String("dir"), Name: String("v1"), Path: String("crates/widget/v1")},
			})
		case "/repos/o/r/contents/crates/widget/v1":
			res, _ = json.Marshal([]*github.RepositoryContent{
				{Type: String("file"), Name: String("_version.cue"), Path: String("crates/widget/v1/_version.cue")},
			})
		default:
			rw.WriteHeader(http.StatusNotFound)
			_, _ = rw.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		_, _ = rw.Write(res)
	})
	r := &gitReader{h: &gitHelper{Client: client, Meta: &utils.Content{GithubContent: utils.GithubContent{Owner: "o", Repo: "r", Path: "crates", Ref: "widget-1.0.0"}}}}

	var lister component.PackageLister = r
	meta, err := lister.ListPackage("widget")
	require.NoError(t, err)
	assert.Len(t, meta.Items, 2)
	assert.Equal(t, "widget/v1/_version.cue", r.RelativePath(meta.Items[1]))

	_, err = lister.ListPackage("absent")
	assert.ErrorIs(t, err, component.ErrPackageNotExist)
}

func TestGiteeReaderListsTags(t *testing.T) {
	client, mux, teardown := giteeSetup()
	defer teardown()
	mux.HandleFunc("/repos/o/r/tags", func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(`[{"name":"widget-1.0.0","commit":{"sha":"c1"}},{"name":"v2.0.0","commit":{"sha":"c2"}}]`))
	})
	r := &giteeReader{h: &giteeHelper{Client: client, Meta: &utils.Content{GiteeContent: utils.GiteeContent{Owner: "o", Repo: "r"}}}}

	tags, err := r.ListTags(context.Background())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"widget-1.0.0": "c1", "v2.0.0": "c2"}, tags)
}

func TestGitlabReaderListsTags(t *testing.T) {
	client, mux, teardown := gitlabSetup(t)
	defer teardown()
	mux.HandleFunc("/projects/7/repository/tags", func(rw http.ResponseWriter, req *http.Request) {
		var tags []*gitlab.Tag
		if p := req.URL.Query().Get("page"); p == "" || p == "1" {
			rw.Header().Set("X-Next-Page", "2")
			tags = []*gitlab.Tag{{Name: "widget-1.0.0", Commit: &gitlab.Commit{ID: "c1"}}}
		} else {
			tags = []*gitlab.Tag{{Name: "widget-1.1.0", Commit: &gitlab.Commit{ID: "c2"}}}
		}
		res, _ := json.Marshal(tags)
		_, _ = rw.Write(res)
	})
	r := &gitlabReader{h: &gitlabHelper{Client: client, Meta: &utils.Content{GitlabContent: utils.GitlabContent{PId: 7}}}}

	tags, err := r.ListTags(context.Background())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"widget-1.0.0": "c1", "widget-1.1.0": "c2"}, tags)
}

func TestGitlabReaderListsOnePackage(t *testing.T) {
	client, mux, teardown := gitlabSetup(t)
	defer teardown()
	mux.HandleFunc("/projects/7/repository/tree", func(rw http.ResponseWriter, req *http.Request) {
		var tree []*gitlab.TreeNode
		switch req.URL.Query().Get("path") {
		case "crates/widget":
			assert.Equal(t, "widget-1.0.0", req.URL.Query().Get("ref"))
			tree = []*gitlab.TreeNode{{Name: "_crate.cue", Type: "blob", Path: "crates/widget/_crate.cue"}}
		default:
			rw.WriteHeader(http.StatusNotFound)
			_, _ = rw.Write([]byte(`{"message":"404 Tree Not Found"}`))
			return
		}
		res, _ := json.Marshal(tree)
		_, _ = rw.Write(res)
	})
	r := &gitlabReader{h: &gitlabHelper{Client: client, Meta: &utils.Content{GitlabContent: utils.GitlabContent{PId: 7, Path: "crates", Ref: "widget-1.0.0"}}}}

	meta, err := r.ListPackage("widget")
	require.NoError(t, err)
	require.Len(t, meta.Items, 1)
	assert.Equal(t, "widget/_crate.cue", r.RelativePath(meta.Items[0]))

	_, err = r.ListPackage("absent")
	assert.ErrorIs(t, err, component.ErrPackageNotExist)
}

func TestGiteeReaderListsOnePackage(t *testing.T) {
	client, mux, teardown := giteeSetup()
	defer teardown()
	mux.HandleFunc("/repos/o/r/contents/", func(rw http.ResponseWriter, req *http.Request) {
		var res []byte
		switch req.URL.Path {
		case "/repos/o/r/contents/crates/widget":
			assert.Equal(t, "widget-1.0.0", req.URL.Query().Get("ref"))
			res, _ = json.Marshal([]*github.RepositoryContent{
				{Type: String("file"), Name: String("_crate.cue"), Path: String("crates/widget/_crate.cue")},
				{Type: String("dir"), Name: String("v1"), Path: String("crates/widget/v1")},
			})
		case "/repos/o/r/contents/crates/widget/v1":
			res, _ = json.Marshal([]*github.RepositoryContent{
				{Type: String("file"), Name: String("_version.cue"), Path: String("crates/widget/v1/_version.cue")},
			})
		default:
			rw.WriteHeader(http.StatusNotFound)
			_, _ = rw.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		_, _ = rw.Write(res)
	})
	r := &giteeReader{h: &giteeHelper{Client: client, Meta: &utils.Content{GiteeContent: utils.GiteeContent{Owner: "o", Repo: "r", Path: "crates", Ref: "widget-1.0.0"}}}}

	var lister component.PackageLister = r
	meta, err := lister.ListPackage("widget")
	require.NoError(t, err)
	assert.Equal(t, "widget", meta.Name)
	require.Len(t, meta.Items, 2)
	assert.Equal(t, "widget/v1/_version.cue", r.RelativePath(meta.Items[1]))

	_, err = lister.ListPackage("absent")
	assert.ErrorIs(t, err, component.ErrPackageNotExist)
}

// A tag page of 100 asks for the next page.
func TestGiteeReaderListsTagsAcrossPages(t *testing.T) {
	client, mux, teardown := giteeSetup()
	defer teardown()
	mux.HandleFunc("/repos/o/r/tags", func(rw http.ResponseWriter, req *http.Request) {
		var list []map[string]interface{}
		switch req.URL.Query().Get("page") {
		case "1":
			for i := 0; i < 100; i++ {
				list = append(list, map[string]interface{}{"name": fmt.Sprintf("widget-1.0.%d", i), "commit": map[string]string{"sha": "c"}})
			}
		case "2":
			list = append(list, map[string]interface{}{"name": "widget-2.0.0", "commit": map[string]string{"sha": "c2"}})
		default:
			t.Errorf("unexpected page %q", req.URL.Query().Get("page"))
		}
		res, _ := json.Marshal(list)
		_, _ = rw.Write(res)
	})
	r := &giteeReader{h: &giteeHelper{Client: client, Meta: &utils.Content{GiteeContent: utils.GiteeContent{Owner: "o", Repo: "r"}}}}

	tags, err := r.ListTags(context.Background())
	require.NoError(t, err)
	assert.Len(t, tags, 101)
	assert.Equal(t, "c2", tags["widget-2.0.0"])
}

// A tag listing the host refuses fails, with the host's answer.
func TestReadersReportARefusedTagListing(t *testing.T) {
	refuse := func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusBadRequest)
		_, _ = rw.Write([]byte(`{"message":"tags are down"}`))
	}
	t.Run("github", func(t *testing.T) {
		client, mux, teardown := setup()
		defer teardown()
		mux.HandleFunc("/repos/o/r/tags", refuse)
		r := &gitReader{h: &gitHelper{Client: client, Meta: &utils.Content{GithubContent: utils.GithubContent{Owner: "o", Repo: "r"}}}}
		_, err := r.ListTags(context.Background())
		require.ErrorContains(t, err, "tags are down")
	})
	t.Run("gitee", func(t *testing.T) {
		client, mux, teardown := giteeSetup()
		defer teardown()
		mux.HandleFunc("/repos/o/r/tags", refuse)
		r := &giteeReader{h: &giteeHelper{Client: client, Meta: &utils.Content{GiteeContent: utils.GiteeContent{Owner: "o", Repo: "r"}}}}
		_, err := r.ListTags(context.Background())
		require.ErrorContains(t, err, "unexpected status 400")
		assert.ErrorContains(t, err, "tags are down")
	})
	t.Run("gitlab", func(t *testing.T) {
		client, mux, teardown := gitlabSetup(t)
		defer teardown()
		mux.HandleFunc("/projects/7/repository/tags", refuse)
		r := &gitlabReader{h: &gitlabHelper{Client: client, Meta: &utils.Content{GitlabContent: utils.GitlabContent{PId: 7}}}}
		_, err := r.ListTags(context.Background())
		require.ErrorContains(t, err, "tags are down")
	})
}

// An empty package directory is no package.
func TestGitlabReaderRefusesAnEmptyPackage(t *testing.T) {
	client, mux, teardown := gitlabSetup(t)
	defer teardown()
	mux.HandleFunc("/projects/7/repository/tree", func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(`[]`))
	})
	r := &gitlabReader{h: &gitlabHelper{Client: client, Meta: &utils.Content{GitlabContent: utils.GitlabContent{PId: 7, Path: "crates"}}}}
	_, err := r.ListPackage("widget")
	assert.ErrorIs(t, err, component.ErrPackageNotExist)
}
