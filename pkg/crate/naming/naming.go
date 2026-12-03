/*
Copyright 2021 The KubeVela Authors.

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

// Package naming holds the crate naming rules shared by the side that writes
// definition names and the side that reads them back: the render service
// derives {crate}-{apiVersion}-{name} when installing a crate, and type
// resolution derives the same string when an Application refers to a crate
// capability. Both must agree exactly, so the derivation lives in one place.
//
// It deliberately imports nothing outside the standard library. pkg/crate
// reaches pkg/appfile transitively (through pkg/definition and
// pkg/workflow/providers), so pkg/appfile cannot import pkg/crate — the same
// constraint that pkg/crate/service/api solves for the renderer interface.
// A stdlib-only leaf package is importable from either side with no cycle.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

const (
	// MaxObjectNameLen is the Kubernetes limit for a metadata.name.
	MaxObjectNameLen = 253
	// MaxLabelValueLen is the Kubernetes limit for a label value.
	MaxLabelValueLen = 63
)

// apiVersionPattern is the required format for a crate line's apiVersion,
// following the Kubernetes API stability level convention (e.g. v1, v2,
// v1beta1, v1alpha2).
var apiVersionPattern = regexp.MustCompile(`^v\d+(alpha\d+|beta\d+)?$`)

// APIVersionPattern returns the source of the apiVersion pattern, for error
// messages that quote the expected format.
func APIVersionPattern() string {
	return apiVersionPattern.String()
}

// IsValidAPIVersion reports whether s is a well-formed crate API line version.
func IsValidAPIVersion(s string) bool {
	return apiVersionPattern.MatchString(s)
}

// DefinitionName derives the installed object name for a crate capability.
// This is the one derivation both the render service and type resolution must
// agree on: change it here or neither side can find what the other wrote.
func DefinitionName(crate, apiVersion, name string) string {
	return TruncateName(crate + "-" + apiVersion + "-" + name)
}

// DefinitionNameOf is the installed name of the definition a type reference
// names: DefinitionName for a crate reference (crate/v<N>/name), the reference
// itself otherwise.
func DefinitionNameOf(typeRef string) string {
	crate, apiVersion, name, ok := ParseReference(typeRef)
	if !ok {
		return typeRef
	}
	return DefinitionName(crate, apiVersion, name)
}

// ParseReference splits a crate reference, crate/v<N>/name, into its
// segments; ok is false for any other string.
func ParseReference(ref string) (crate, apiVersion, name string, ok bool) {
	parts := strings.Split(ref, "/")
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" || !IsValidAPIVersion(parts[1]) {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// Reference is the crate/v<N>/name reference an Application names a
// crate-backed definition by.
func Reference(crate, apiVersion, name string) string {
	return crate + "/" + apiVersion + "/" + name
}

// TruncateName keeps a derived definition name within the Kubernetes
// object-name limit.
func TruncateName(name string) string {
	return TruncateWithHash(name, MaxObjectNameLen)
}

// TruncateWithHash keeps s within max bytes, appending a stable 8-char digest of
// the full value so two long values sharing a prefix stay distinct.
func TruncateWithHash(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	if max <= 9 {
		return s[:max]
	}
	sum := sha256.Sum256([]byte(s))
	suffix := "-" + hex.EncodeToString(sum[:])[:8]
	prefix := strings.TrimRight(s[:max-len(suffix)], ".")
	if prefix == "" {
		return s[:max]
	}
	return prefix + suffix
}

// OwnedApplicationName is the name of the Application the render service
// writes for a crate, in the system namespace.
func OwnedApplicationName(crate string) string {
	return "crate-" + crate
}
