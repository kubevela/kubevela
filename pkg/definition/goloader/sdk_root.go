/*
Copyright 2025 The KubeVela Authors.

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

package goloader

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/mod/modfile"
	"k8s.io/klog/v2"
)

// SDKDirEnv names a local KubeVela checkout to compile Go definitions
// against, in place of the version the definition module requires. It wins
// over the automatic lookup.
const SDKDirEnv = "VELA_SDK_DIR"

// kubeVelaModule is the module path a local SDK checkout must declare.
const kubeVelaModule = "github.com/oam-dev/kubevela"

// isKubeVelaCheckout reports whether dir holds a go.mod whose module
// directive is exactly the KubeVela module.
func isKubeVelaCheckout(dir string) bool {
	content, err := os.ReadFile(filepath.Join(dir, "go.mod")) //nolint:gosec // G304: probing a candidate SDK directory
	if err != nil {
		return false
	}
	return modfile.ModulePath(content) == kubeVelaModule
}

// trustedSDKDir reports whether dir may be adopted automatically as the
// KubeVela SDK: it is a KubeVela checkout, and on Unix neither the directory
// nor its go.mod is writable by everyone or by a group other than the user's
// own, and both are owned by an account ownerTrusted accepts. Another local
// user cannot plant one in a shared ancestor directory. On Windows, where
// these checks would need ACLs, nothing is adopted automatically.
func trustedSDKDir(dir string, cwdOwner int) bool {
	if !isKubeVelaCheckout(dir) {
		return false
	}
	if !trustedLocalPath(dir, cwdOwner) || !trustedLocalPath(filepath.Join(dir, "go.mod"), cwdOwner) {
		klog.V(2).Infof("not using %s as the KubeVela SDK: it is owned by another account (not the current user, root or the owner of the working directory), is writable by everyone or by a group other than yours, or this is Windows, where it is not adopted automatically (set %s to use it)", dir, SDKDirEnv)
		return false
	}
	return true
}

// findKubeVelaRoot returns a local KubeVela checkout to compile Go
// definitions against, or "" to use the version the definition module
// requires from the module cache. In order:
//
//  1. SDKDirEnv, when set: it must be an absolute path to a KubeVela
//     checkout, or loading fails.
//  2. The nearest ancestor of the working directory that is a trusted
//     KubeVela checkout (trustedSDKDir), so developers working inside the
//     kubevela repository build against their tree.
//  3. $GOPATH/src/github.com/oam-dev/kubevela (GOPATH defaulting to
//     $HOME/go), when that is an absolute path and a trusted checkout.
func findKubeVelaRoot() (string, error) {
	if dir := os.Getenv(SDKDirEnv); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("%s=%q must be an absolute path", SDKDirEnv, dir)
		}
		if !isKubeVelaCheckout(dir) {
			return "", fmt.Errorf("%s=%q is not a KubeVela checkout: its go.mod must declare module %s", SDKDirEnv, dir, kubeVelaModule)
		}
		return filepath.Clean(dir), nil
	}

	cwdOwner := -1
	if cwd, err := os.Getwd(); err == nil {
		cwdOwner = pathOwner(cwd)
		current := cwd
		for {
			if trustedSDKDir(current, cwdOwner) {
				return current, nil
			}
			parent := filepath.Dir(current)
			if parent == current {
				break
			}
			current = parent
		}
	}

	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		if home := os.Getenv("HOME"); home != "" {
			gopath = filepath.Join(home, "go")
		}
	}
	if gopath != "" {
		kubevelaPath := filepath.Join(gopath, "src", "github.com", "oam-dev", "kubevela")
		if filepath.IsAbs(kubevelaPath) && trustedSDKDir(kubevelaPath, cwdOwner) {
			return kubevelaPath, nil
		}
	}

	return "", nil
}

// ownerTrusted reports whether a directory owned by uid may be adopted as the
// SDK when euid runs vela from a directory owned by cwdOwner (-1 if unknown).
// The invoking user and root are trusted, and so is the owner of the working
// directory: a bind-mounted checkout, or a CI checkout used by a container
// running as another uid, is owned by its host user, the same one that owns
// the directory vela runs in. Another account, which could have planted a
// decoy SDK in a shared ancestor directory, is not.
func ownerTrusted(uid, euid, cwdOwner int) bool {
	return uid == euid || uid == 0 || (cwdOwner >= 0 && uid == cwdOwner)
}

// modeTrusted reports whether a path with mode perm and group gid is safe to
// adopt: not writable by everyone, and group-writable only by primaryGid.
func modeTrusted(perm os.FileMode, gid, primaryGid int) bool {
	return perm&0o002 == 0 && (perm&0o020 == 0 || gid == primaryGid)
}
