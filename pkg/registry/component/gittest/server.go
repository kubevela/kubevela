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

// Package gittest serves in-memory git repositories over the smart HTTP
// protocol, for tests of the git registry transport.
package gittest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-billy/v5/memfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
	"github.com/go-git/go-git/v5/storage/memory"
)

// Server serves repositories at <URL>/<name>.git.
type Server struct {
	*httptest.Server
	// Token, when set, is the password every request must carry.
	Token string

	mu    sync.Mutex
	repos map[string]*Repo
	// Uploads counts upload-pack requests, which is what a fetch costs.
	Uploads int
	// Lists counts reference advertisements, which is what listing tags costs.
	Lists int
	// Errors are the upload-pack failures the server answered with.
	Errors []error
}

// Repo is one served repository.
type Repo struct {
	repo    *git.Repository
	storage *memory.Storage
}

// NewServer starts a server; the caller closes it.
func NewServer() *Server {
	s := &Server{repos: map[string]*Repo{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Repo returns the repository served at <URL>/<name>.git, creating it empty.
func (s *Server) Repo(name string) *Repo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.repos[name]; ok {
		return r
	}
	st := memory.NewStorage()
	repo, err := git.Init(st, memfs.New())
	if err != nil {
		panic(err)
	}
	r := &Repo{repo: repo, storage: st}
	s.repos[name] = r
	return r
}

// RepoURL is the URL of the repository name.
func (s *Server) RepoURL(name string) string {
	return s.Server.URL + "/" + name + ".git"
}

// Commit writes files (path to content) over the worktree, removing paths
// whose content is empty, and commits them. It returns the commit hash.
func (r *Repo) Commit(files map[string]string) string {
	wt, err := r.repo.Worktree()
	if err != nil {
		panic(err)
	}
	for p, content := range files {
		if content == "" {
			_ = wt.Filesystem.Remove(p)
			continue
		}
		f, err := wt.Filesystem.Create(p)
		if err != nil {
			panic(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			panic(err)
		}
		_ = f.Close()
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		panic(err)
	}
	h, err := wt.Commit("commit", &git.CommitOptions{
		AllowEmptyCommits: true,
		Author:            &object.Signature{Name: "test", Email: "test@example.com", When: time.Unix(0, 0)},
	})
	if err != nil {
		panic(err)
	}
	return h.String()
}

// Tag tags commit as name, annotated when annotated is set.
func (r *Repo) Tag(name, commit string, annotated bool) {
	var opts *git.CreateTagOptions
	if annotated {
		opts = &git.CreateTagOptions{Message: name, Tagger: &object.Signature{Name: "test", Email: "test@example.com", When: time.Unix(0, 0)}}
	}
	_ = r.repo.DeleteTag(name)
	if _, err := r.repo.CreateTag(name, plumbing.NewHash(commit), opts); err != nil {
		panic(err)
	}
}

func (s *Server) serve(w http.ResponseWriter, req *http.Request) {
	if s.Token != "" {
		if _, pw, ok := req.BasicAuth(); !ok || pw != s.Token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	path := strings.TrimPrefix(req.URL.Path, "/")
	name, rest, ok := strings.Cut(path, ".git/")
	s.mu.Lock()
	repo, found := s.repos[name]
	s.mu.Unlock()
	if !ok || !found {
		http.NotFound(w, req)
		return
	}
	ep, err := transport.NewEndpoint(s.RepoURL(name))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	srv := server.NewServer(server.MapLoader{ep.String(): repo.storage})
	sess, err := srv.NewUploadPackSession(ep, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = sess.Close() }()

	switch {
	case rest == "info/refs" && req.URL.Query().Get("service") == "git-upload-pack":
		s.mu.Lock()
		s.Lists++
		s.mu.Unlock()
		refs, err := sess.AdvertisedReferencesContext(req.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		enc := pktline.NewEncoder(w)
		_ = enc.EncodeString("# service=git-upload-pack\n")
		_ = enc.Flush()
		_ = refs.Encode(w)
	case rest == "git-upload-pack" && req.Method == http.MethodPost:
		s.mu.Lock()
		s.Uploads++
		s.mu.Unlock()
		up := packp.NewUploadPackRequest()
		if err := up.UploadRequest.Decode(req.Body); err != nil {
			s.Errors = append(s.Errors, err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// A clone sends no haves. go-git's server refuses the shallow
		// capability, so it is taken off the request and the whole history
		// is sent, after the empty shallow update a shallow client expects.
		shallow := !up.Depth.IsZero()
		up.Capabilities.Delete(capability.Shallow)
		up.Depth = packp.DepthCommits(0)
		resp, err := sess.UploadPack(context.Background(), up)
		if err != nil {
			s.Errors = append(s.Errors, err)
			http.Error(w, fmt.Sprintf("upload-pack: %v", err), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		if shallow {
			_ = pktline.NewEncoder(w).Flush()
		}
		_ = resp.Encode(w)
	default:
		http.NotFound(w, req)
	}
}
