//go:build !windows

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
	"os"
	"syscall"
)

// trustedLocalPath reports whether path may be adopted as part of a local
// KubeVela SDK: it is not writable by everyone, it is group-writable only
// when the group is the invoking user's primary group (the user-private-group
// convention behind umask 002), and its owner passes ownerTrusted. cwdOwner
// is the uid owning the working directory, or -1.
func trustedLocalPath(path string, cwdOwner int) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	if !modeTrusted(info.Mode().Perm(), int(st.Gid), os.Getgid()) {
		return false
	}
	return ownerTrusted(int(st.Uid), os.Getuid(), cwdOwner)
}

// pathOwner returns the uid owning path, or -1 if it cannot be read.
func pathOwner(path string) int {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1
	}
	return int(st.Uid)
}
