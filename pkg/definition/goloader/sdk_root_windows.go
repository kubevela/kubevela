//go:build windows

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

// trustedLocalPath always reports false on Windows. Windows has no Unix owner
// or mode bits, and telling who can write a directory needs its ACL, so a
// local KubeVela checkout is never adopted automatically there: another user
// could otherwise plant one in a shared ancestor directory or GOPATH. Set
// VELA_SDK_DIR to compile against a local checkout.
func trustedLocalPath(string, int) bool {
	return false
}

// pathOwner is not used on Windows, where ownership is not checked.
func pathOwner(string) int { return -1 }
