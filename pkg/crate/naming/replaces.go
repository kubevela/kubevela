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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// The keys a definition that replaces older definition names carries: one
// label per name, for selecting the definitions that claim a name, and one
// annotation holding the names exactly, since a label key cannot hold a
// crate reference or a long name. They match apis/types.
const (
	// LabelReplacesPrefix starts the label a definition carries, set to
	// "true", for each name it replaces.
	LabelReplacesPrefix = "replaces.definition.oam.dev/"
	// AnnoReplacesKey holds the names a definition replaces, sorted and
	// comma-separated.
	AnnoReplacesKey = "definition.oam.dev/replaces"
)

var (
	// labelNamePattern is the Kubernetes rule for the name part of a label key.
	labelNamePattern = regexp.MustCompile(`^([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9]$`)
	// subdomainPattern is the Kubernetes rule for a definition's object name.
	subdomainPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	// dnsLabelPattern is the Kubernetes rule for a crate name.
	dnsLabelPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

// ReplacesLabel is the label key a definition replacing old carries. The key
// is old itself when it is a valid label name of at most 63 characters;
// otherwise it is old with "/" read as ".", cut to fit, and an 8-character
// digest of old, so a crate reference and a long name each get a stable key
// of their own.
func ReplacesLabel(old string) string {
	if len(old) <= MaxLabelValueLen && labelNamePattern.MatchString(old) {
		return LabelReplacesPrefix + old
	}
	sum := sha256.Sum256([]byte(old))
	suffix := "-" + hex.EncodeToString(sum[:])[:8]
	prefix := strings.ReplaceAll(old, "/", ".")
	if max := MaxLabelValueLen - len(suffix); len(prefix) > max {
		prefix = prefix[:max]
	}
	prefix = strings.TrimRight(prefix, ".-_")
	if prefix == "" {
		return LabelReplacesPrefix + strings.TrimPrefix(suffix, "-")
	}
	return LabelReplacesPrefix + prefix + suffix
}

// CheckReplacedName reports whether old can be replaced: a definition name, or
// a crate reference, <crate>/<line>/<name>, never pinned to a revision.
func CheckReplacedName(old string) error {
	switch {
	case old == "":
		return fmt.Errorf("replaces lists an empty name")
	case strings.Contains(old, "@"):
		return fmt.Errorf("replaces: %q is pinned to a revision; a pinned type always renders that revision, so name the definition without @<revision>", old)
	case strings.Count(old, "/") == 1:
		return fmt.Errorf("replaces: %q has two segments; write a definition name, or <crate>/<line>/<name>", old)
	}
	if crate, _, name, ok := ParseReference(old); ok {
		// A crate and a member name are each a label value, so each is held
		// to 63 characters.
		if len(crate) <= MaxLabelValueLen && dnsLabelPattern.MatchString(crate) &&
			len(name) <= MaxLabelValueLen && subdomainPattern.MatchString(name) {
			return nil
		}
	} else if len(old) <= MaxObjectNameLen && subdomainPattern.MatchString(old) {
		return nil
	}
	return fmt.Errorf("replaces: %q is not a definition name or <crate>/<line>/<name>", old)
}

// ReplacesStamp returns the labels and the annotation value a definition
// replacing olds carries. Nothing replaced gives no labels and an empty value.
func ReplacesStamp(olds []string) (map[string]string, string, error) {
	if len(olds) == 0 {
		return nil, "", nil
	}
	names, err := checkReplacedNames(olds)
	if err != nil {
		return nil, "", err
	}
	labels := make(map[string]string, len(names))
	for _, old := range names {
		labels[ReplacesLabel(old)] = "true"
	}
	return labels, strings.Join(names, ","), nil
}

// ReplacesOf reads the names a definition replaces from its annotation and
// checks that its labels agree: every name has its label, set to "true", and
// every replaces label is the label of a name. It is nil for a definition
// that replaces nothing.
func ReplacesOf(labels, annotations map[string]string) ([]string, error) {
	value, annotated := annotations[AnnoReplacesKey]
	var names []string
	if annotated {
		var err error
		if names, err = checkReplacedNames(strings.Split(value, ",")); err != nil {
			return nil, fmt.Errorf("annotation %s: %w", AnnoReplacesKey, err)
		}
	}
	want := make(map[string]string, len(names))
	for _, old := range names {
		key := ReplacesLabel(old)
		want[key] = old
		got, ok := labels[key]
		if !ok {
			return nil, fmt.Errorf("annotation %s names %q but label %s is missing", AnnoReplacesKey, old, key)
		}
		if got != "true" {
			return nil, fmt.Errorf("label %s is %q, must be \"true\"", key, got)
		}
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !strings.HasPrefix(key, LabelReplacesPrefix) {
			continue
		}
		if _, ok := want[key]; ok {
			continue
		}
		if !annotated {
			return nil, fmt.Errorf("label %s is set but annotation %s is missing", key, AnnoReplacesKey)
		}
		return nil, fmt.Errorf("label %s matches no name in annotation %s", key, AnnoReplacesKey)
	}
	return names, nil
}

// IsReplacesKey reports whether key is one of the labels or the annotation
// that record what a definition replaces.
func IsReplacesKey(key string) bool {
	return key == AnnoReplacesKey || strings.HasPrefix(key, LabelReplacesPrefix)
}

// checkReplacedNames checks each name and returns them sorted, refusing a
// name listed twice.
func checkReplacedNames(olds []string) ([]string, error) {
	seen := make(map[string]bool, len(olds))
	names := make([]string, 0, len(olds))
	for _, old := range olds {
		if err := CheckReplacedName(old); err != nil {
			return nil, err
		}
		if seen[old] {
			return nil, fmt.Errorf("replaces: %q is listed twice", old)
		}
		seen[old] = true
		names = append(names, old)
	}
	sort.Strings(names)
	return names, nil
}
