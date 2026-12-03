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
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/google/go-github/v32/github"
	gitlab "gitlab.com/gitlab-org/api/client-go"

	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// maxTagPages bounds a tag listing at 100 tags a page.
const maxTagPages = 50

var (
	_ component.TagLister     = &gitReader{}
	_ component.TagLister     = &giteeReader{}
	_ component.TagLister     = &gitlabReader{}
	_ component.PackageLister = &gitReader{}
	_ component.PackageLister = &giteeReader{}
	_ component.PackageLister = &gitlabReader{}
)

// ListTags lists the repository's tags, each with the commit it names.
func (g *gitReader) ListTags(ctx context.Context) (map[string]string, error) {
	c := g.h.Meta.GithubContent
	tags := map[string]string{}
	opts := &github.ListOptions{PerPage: 100}
	for i := 0; i < maxTagPages; i++ {
		page, resp, err := g.h.Client.Repositories.ListTags(ctx, c.Owner, c.Repo, opts)
		if err != nil {
			return nil, WrapErrRateLimit(err)
		}
		for _, t := range page {
			tags[t.GetName()] = t.GetCommit().GetSHA()
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return tags, nil
}

// ListPackage lists the files of one package directory, at the reader's ref.
func (g *gitReader) ListPackage(name string) (SourceMeta, error) {
	items, err := g.listAddonMeta(name)
	if err != nil {
		return SourceMeta{}, packageNotExist(err, name)
	}
	return SourceMeta{Name: name, Items: items}, nil
}

// ListTags lists the repository's tags, each with the commit it names.
func (g *giteeReader) ListTags(ctx context.Context) (map[string]string, error) {
	c := g.h.Meta.GiteeContent
	tags := map[string]string{}
	for page := 1; page <= maxTagPages; page++ {
		u := fmt.Sprintf("%s/repos/%s/%s/tags?per_page=100&page=%d", strings.TrimRight(g.h.Client.BaseURL.String(), "/"), c.Owner, c.Repo, page)
		var list []struct {
			Name   string `json:"name"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		if err := g.h.Client.getJSON(ctx, u, &list); err != nil {
			return nil, err
		}
		for _, t := range list {
			tags[t.Name] = t.Commit.SHA
		}
		if len(list) < 100 {
			break
		}
	}
	return tags, nil
}

// ListPackage lists the files of one package directory, at the reader's ref.
func (g *giteeReader) ListPackage(name string) (SourceMeta, error) {
	items, err := g.listAddonMeta(name)
	if err != nil {
		return SourceMeta{}, packageNotExist(err, name)
	}
	return SourceMeta{Name: name, Items: items}, nil
}

// ListTags lists the project's tags, each with the commit it names.
func (g *gitlabReader) ListTags(ctx context.Context) (map[string]string, error) {
	tags := map[string]string{}
	opts := &gitlab.ListTagsOptions{ListOptions: gitlab.ListOptions{PerPage: 100, Page: 1}}
	for i := 0; i < maxTagPages; i++ {
		page, resp, err := g.h.Client.Tags.ListTags(g.GetProjectID(), opts, gitlab.WithContext(ctx))
		if err != nil {
			return nil, err
		}
		for _, t := range page {
			if t.Commit != nil {
				tags[t.Name] = t.Commit.ID
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return tags, nil
}

// ListPackage lists the files of one package directory, at the reader's ref.
func (g *gitlabReader) ListPackage(name string) (SourceMeta, error) {
	items, err := g.listAddonItem(nil, path.Join(g.GetProjectPath(), name))
	if err != nil {
		return SourceMeta{}, packageNotExist(err, name)
	}
	if len(items) == 0 {
		return SourceMeta{}, fmt.Errorf("%q: %w", name, component.ErrPackageNotExist)
	}
	return SourceMeta{Name: name, Items: items}, nil
}

// packageNotExist reports a missing package directory as ErrPackageNotExist.
func packageNotExist(err error, name string) error {
	if err = asNotFound(err, name); errors.Is(err, ErrFileNotFound) || errors.Is(err, gitlab.ErrNotFound) {
		return fmt.Errorf("%q: %w: %w", name, component.ErrPackageNotExist, err)
	}
	return err
}

// getJSON decodes a Gitee API answer into out.
func (c *Client) getJSON(ctx context.Context, u string, out interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("gitee %s: unexpected status %d: %s", u, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, out)
}
