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

package naming

import (
	"fmt"
	"strings"
)

// The identity keys a crate-backed definition carries. They match
// apis/types (LabelDefinitionCrate and its siblings), restated here because
// this package imports only the standard library.
const (
	LabelCrateKey      = "definition.oam.dev/crate"
	LabelAPIVersionKey = "definition.oam.dev/crate-api-version"
	LabelNameKey       = "definition.oam.dev/name"
	AnnoFullNameKey    = "definition.oam.dev/crate-full-name"
)

// Stamp is the identity a crate-backed definition carries: its spec fields,
// its object name, the full-name annotation and the three identity labels.
type Stamp struct {
	Crate           string
	APIVersion      string
	ObjectName      string
	FullName        string
	LabelCrate      string
	LabelAPIVersion string
	LabelName       string
}

// CheckStamp reports whether every part of a crate-backed definition's
// identity agrees with its spec.crate and spec.apiVersion, and returns the
// short definition name. The full-name annotation is what carries the short
// name untruncated; the object name and the name label are derived from it.
func CheckStamp(s Stamp) (string, error) {
	if s.FullName == "" {
		return "", fmt.Errorf("annotation %s is missing: a crate-backed definition must carry %q",
			AnnoFullNameKey, s.Crate+"-"+s.APIVersion+"-<name>")
	}
	prefix := s.Crate + "-" + s.APIVersion + "-"
	short := strings.TrimPrefix(s.FullName, prefix)
	if short == "" {
		return "", fmt.Errorf("annotation %s %q has no name after %q", AnnoFullNameKey, s.FullName, prefix)
	}
	if short == s.FullName {
		return "", fmt.Errorf("annotation %s %q does not start with %q, as spec.crate %q and spec.apiVersion %q require",
			AnnoFullNameKey, s.FullName, prefix, s.Crate, s.APIVersion)
	}
	if want := DefinitionName(s.Crate, s.APIVersion, short); s.ObjectName != want {
		return "", fmt.Errorf("metadata.name %q must be %q, derived from spec.crate, spec.apiVersion and annotation %s",
			s.ObjectName, want, AnnoFullNameKey)
	}
	for _, l := range []struct{ key, got, want string }{
		{LabelCrateKey, s.LabelCrate, s.Crate},
		{LabelAPIVersionKey, s.LabelAPIVersion, s.APIVersion},
		{LabelNameKey, s.LabelName, TruncateWithHash(short, MaxLabelValueLen)},
	} {
		if l.got != l.want {
			return "", fmt.Errorf("label %s is %q, must be %q", l.key, l.got, l.want)
		}
	}
	return short, nil
}

// ReferenceOf returns the crate/v<N>/name reference an Application names a
// crate-backed definition by. ok is false for a definition outside any crate
// and for one whose identity does not agree with itself.
func ReferenceOf(s Stamp) (ref string, ok bool) {
	if s.Crate == "" || s.APIVersion == "" {
		return "", false
	}
	short, err := CheckStamp(s)
	if err != nil {
		return "", false
	}
	return Reference(s.Crate, s.APIVersion, short), true
}

// StampFrom reads a definition's identity from its spec fields, name, labels
// and annotations.
func StampFrom(crate, apiVersion, objectName string, labels, annotations map[string]string) Stamp {
	return Stamp{
		Crate:           crate,
		APIVersion:      apiVersion,
		ObjectName:      objectName,
		FullName:        annotations[AnnoFullNameKey],
		LabelCrate:      labels[LabelCrateKey],
		LabelAPIVersion: labels[LabelAPIVersionKey],
		LabelName:       labels[LabelNameKey],
	}
}

// IdentityLabels returns the labels a crate-backed definition named name
// carries.
func IdentityLabels(crate, apiVersion, name string) map[string]string {
	return map[string]string{
		LabelCrateKey:      crate,
		LabelAPIVersionKey: apiVersion,
		LabelNameKey:       TruncateWithHash(name, MaxLabelValueLen),
	}
}

// FullName is the untruncated {crate}-{apiVersion}-{name} the full-name
// annotation carries.
func FullName(crate, apiVersion, name string) string {
	return crate + "-" + apiVersion + "-" + name
}

// IsIdentityKey reports whether key is one of the labels or annotations
// derived from a crate-backed definition's identity.
func IsIdentityKey(key string) bool {
	switch key {
	case LabelCrateKey, LabelAPIVersionKey, LabelNameKey, AnnoFullNameKey:
		return true
	}
	return false
}
