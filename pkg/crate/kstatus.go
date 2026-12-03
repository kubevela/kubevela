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

package crate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	// KStatusField is the _crate.cue and v<N>/_version.cue block that says how
	// the scope's auxiliary tier is judged healthy.
	KStatusField = "kstatus"
	// KStatusExcludeMarker, as the leading comment of an auxiliary YAML
	// document or CUE file, leaves that object out of its tier's check.
	KStatusExcludeMarker = "+kstatus=exclude"
)

// TierKStatus is how an auxiliary tier is judged healthy. The zero value is
// the default: kstatus checks every object, not strictly.
type TierKStatus struct {
	// Disabled makes the tier healthy once its objects are applied, as
	// kstatus: enabled: false sets it.
	Disabled bool
	// Strict waits for Ready=True, Established=True or a caught-up observed
	// generation from a kind kstatus has no rules for, which kstatus otherwise
	// calls ready.
	Strict bool
	// Exclude are the scope's objects marked +kstatus=exclude.
	Exclude []ObjectRef
}

// ObjectRef names an object by group, kind and name.
type ObjectRef struct {
	Group string
	Kind  string
	Name  string
}

// RefOf is obj's group, kind and name.
func RefOf(obj map[string]interface{}) ObjectRef {
	u := unstructured.Unstructured{Object: obj}
	gvk := u.GroupVersionKind()
	return ObjectRef{Group: gvk.Group, Kind: gvk.Kind, Name: u.GetName()}
}

// readTierKStatus reads the kstatus block of the CUE file at p. It holds
// enabled and strict only; objects are excluded by marking them. A key it
// does not know is an error, so a typo cannot read as the default.
func readTierKStatus(fsys fs.FS, p string) (TierKStatus, error) {
	field, exists, err := lookupCUEField(fsys, p, KStatusField)
	if err != nil || !exists {
		return TierKStatus{}, err
	}
	raw, err := field.MarshalJSON()
	if err != nil {
		return TierKStatus{}, fmt.Errorf("%s: %s: %w", p, KStatusField, err)
	}
	var block struct {
		Enabled *bool `json:"enabled"`
		Strict  bool  `json:"strict"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&block); err != nil {
		return TierKStatus{}, fmt.Errorf("%s: %s must be a block of enabled (on by default for a crate's auxiliary tiers) and strict; mark an object %s to leave it out: %s",
			p, KStatusField, KStatusExcludeMarker, strings.TrimPrefix(err.Error(), "json: "))
	}
	return TierKStatus{Disabled: block.Enabled != nil && !*block.Enabled, Strict: block.Strict}, nil
}

// markedObjects are the objects of one auxiliary file that carry the exclude
// marker, decoded from it in order.
func markedObjects(name string, data []byte, decoded []map[string]interface{}) ([]ObjectRef, error) {
	var marks []bool
	if strings.HasSuffix(name, ".cue") {
		marks = []bool{cueFileMarked(data)}
	} else {
		marks = yamlDocumentsMarked(data)
	}
	var refs []ObjectRef
	for i, marked := range marks {
		if !marked {
			continue
		}
		if len(marks) != len(decoded) {
			return nil, fmt.Errorf("cannot tell which object %s marks: the file's documents do not line up with its objects", KStatusExcludeMarker)
		}
		refs = append(refs, RefOf(decoded[i]))
	}
	return refs, nil
}

// yamlDocumentStart is the separator line between YAML documents.
var yamlDocumentStart = regexp.MustCompile(`^---(\s|$)`)

// yamlDocumentsMarked reports, per document of a YAML file in order, whether
// its leading comment carries the exclude marker. Documents that hold nothing
// are left out, as the decoder leaves them out.
func yamlDocumentsMarked(data []byte) []bool {
	var marked []bool
	var doc []string
	flush := func() {
		if hasContent(doc, "#") {
			marked = append(marked, leadingMarker(doc, "#"))
		}
		doc = nil
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), len(data)+1)
	for sc.Scan() {
		line := sc.Text()
		if yamlDocumentStart.MatchString(line) {
			flush()
			continue
		}
		doc = append(doc, line)
	}
	flush()
	return marked
}

// cueFileMarked reports whether a CUE file's leading comment carries the
// exclude marker.
func cueFileMarked(data []byte) bool {
	return leadingMarker(strings.Split(string(data), "\n"), "//")
}

// leadingMarker reports whether the comment lines before the first line of
// content carry the exclude marker on a line of their own.
func leadingMarker(lines []string, comment string) bool {
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, comment) {
			return false
		}
		if strings.TrimSpace(strings.TrimPrefix(t, comment)) == KStatusExcludeMarker {
			return true
		}
	}
	return false
}

func hasContent(lines []string, comment string) bool {
	for _, line := range lines {
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, comment) {
			return true
		}
	}
	return false
}
