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
	"fmt"
	"path"
	"regexp"
	"strings"
)

// pseudoCommit is the commit a Go pseudo-version names, e.g. v0.6.1-0.20241210074645-d8a85b26c862.
var pseudoCommit = regexp.MustCompile(`[-.]\d{14}-([0-9a-f]{12})$`)

// pinnedRef is the git ref of a module version kubevela's go.mod pins at tag: the commit of a pseudo-version, or the
// tag itself.
func pinnedRef(goMod, module string) (string, error) {
	for _, l := range strings.Split(goMod, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && (f[0] == module || (f[0] == "require" && len(f) >= 3 && f[1] == module)) {
			v := f[1]
			if f[0] == "require" {
				v = f[2]
			}
			if m := pseudoCommit.FindStringSubmatch(v); m != nil {
				return m[1], nil
			}
			return v, nil
		}
	}
	return "", fmt.Errorf("go.mod has no %s", module)
}

// workflowRef is the workflow ref a kubevela tag builds with: the one its go.mod pins, unless wf names its own.
func workflowRef(kv, wf repo, tag string) (string, error) {
	if wf.pin != "" {
		return wf.pin, nil
	}
	if project == workflowProject {
		return tag, nil
	}
	goMod, err := kv.show(tag, "go.mod")
	if err != nil {
		return "", err
	}
	return pinnedRef(string(goMod), "github.com/kubevela/workflow")
}

// pkgRef is the kubevela/pkg ref a kubevela tag builds with: the one its go.mod pins, unless pk names its own.
func pkgRef(kv, pk repo, tag string) (string, error) {
	if pk.pin != "" {
		return pk.pin, nil
	}
	goMod, err := kv.show(tag, "go.mod")
	if err != nil {
		return "", err
	}
	return pinnedRef(string(goMod), "github.com/kubevela/pkg")
}

// flatProviders is whether a tag has the layout before $params, with each provider a package in scope inside
// vela/op: KubeVela before 1.10, workflow before 0.7.
func flatProviders(kv, wf repo, tag, wfRef string) bool {
	if project == workflowProject {
		_, err := wf.show(wfRef, "pkg/providers/compiler.go")
		return err != nil
	}
	_, err := kv.show(tag, "pkg/stdlib/op.cue")
	return err == nil
}

// opIndex maps each wrapper function at a kubevela tag to the provider function behind it. Before 1.10 vela/op is
// kubevela's and workflow's op.cue, and vela/ql kubevela's ql.cue, mostly aliases; from 1.10 vela/op is assembled from
// both repositories' legacy provider files. A function a legacy file declares that its package doesn't is vela/op's
// own.
func opIndex(kv, wf repo, tag string) (wrappers, error) {
	wfRef, err := workflowRef(kv, wf, tag)
	if err != nil {
		return nil, err
	}
	out := wrappers{opPackage: {}, qlPackage: {}}
	add := func(wrapper string, m map[string]Use) {
		for k, v := range m {
			out[wrapper][k] = v
		}
	}
	if flatProviders(kv, wf, tag, wfRef) {
		type wrapperFile struct {
			r       repo
			ref     string
			file    string
			wrapper string
		}
		files := []wrapperFile{{wf, wfRef, "pkg/stdlib/actions/v1/op.cue", opPackage}}
		if project == kubevelaProject {
			files = append(files, wrapperFile{kv, tag, "pkg/stdlib/op.cue", opPackage}, wrapperFile{kv, tag, "pkg/stdlib/ql.cue", qlPackage})
		}
		for _, s := range files {
			src, err := s.r.show(s.ref, s.file)
			if err != nil {
				return nil, err
			}
			m, err := opAliases(s.wrapper, src)
			if err != nil {
				return nil, err
			}
			add(s.wrapper, m)
		}
		return out, nil
	}
	for _, s := range []struct {
		r   repo
		ref string
		dir string
	}{{kv, tag, "pkg/workflow/providers/legacy"}, {wf, wfRef, "pkg/providers/legacy"}} {
		files, err := s.r.files(s.ref, path.Dir(s.dir))
		if err != nil {
			return nil, err
		}
		for _, f := range cueFiles(files) {
			if !strings.HasPrefix(f, s.dir+"/") {
				continue
			}
			own, err := legacyOwn(s.r, s.ref, files, f)
			if err != nil {
				return nil, err
			}
			src, err := s.r.show(s.ref, f)
			if err != nil {
				return nil, err
			}
			pkg, _ := legacyCounterpart(files, f)
			m, err := legacyFunctions(pkg, src)
			if err != nil {
				return nil, fmt.Errorf("%s at %s: %w", f, s.ref, err)
			}
			for k := range own {
				m[k] = Use{Package: opPackage, Function: k}
			}
			add(opPackage, m)
		}
	}
	return out, nil
}
