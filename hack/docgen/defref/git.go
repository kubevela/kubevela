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

package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
)

// repo reads a git repository's tags and files at a tag without checking anything out.
// repo is a git checkout. pin, for a workflow checkout, is the ref to read instead of the one kubevela pins.
type repo struct {
	dir string
	pin string
}

func (r repo) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...) // #nosec G204
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

func (r repo) tags() ([]string, error) {
	out, err := r.git("tag", "-l", "v*")
	return strings.Fields(out), err
}

// files lists the files under dir at ref.
func (r repo) files(ref, dir string) ([]string, error) {
	out, err := r.git("ls-tree", "-r", "--name-only", ref, "--", dir)
	return strings.Fields(out), err
}

// show is a file's content at ref.
func (r repo) show(ref, path string) ([]byte, error) {
	out, err := r.git("show", ref+":"+path)
	return []byte(out), err
}

// log lists the commits after from up to to that touched path, newest first.
func (r repo) log(from, to, path string) ([]Commit, error) {
	out, err := r.git("log", "--no-merges", "--format=%H%x09%s", from+".."+to, "--", path)
	if err != nil {
		return nil, err
	}
	var cs []Commit
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if sha, subject, ok := strings.Cut(l, "\t"); ok {
			cs = append(cs, Commit{SHA: sha, Subject: subject})
		}
	}
	return cs, nil
}
