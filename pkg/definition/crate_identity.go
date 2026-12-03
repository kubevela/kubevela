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

package definition

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

// crateIdentity returns the spec.crate and spec.apiVersion of a definition
// spec, empty for a definition outside any crate.
func crateIdentity(spec map[string]interface{}) (string, string) {
	crate, _ := spec["crate"].(string)
	apiVersion, _ := spec["apiVersion"].(string)
	return crate, apiVersion
}

// stampCrateIdentity names a crate-backed definition from its CUE key, the
// short definition name, and writes the identity labels and annotation. A
// definition outside any crate keeps its key as its name.
func stampCrateIdentity(def *Definition, spec map[string]interface{}, labels, annotations map[string]string) {
	crate, apiVersion := crateIdentity(spec)
	if crate == "" || apiVersion == "" {
		return
	}
	short := def.GetName()
	def.SetName(naming.DefinitionName(crate, apiVersion, short))
	for k, v := range naming.IdentityLabels(crate, apiVersion, short) {
		labels[k] = v
	}
	annotations[naming.AnnoFullNameKey] = naming.FullName(crate, apiVersion, short)
}

// checkAuthoredIdentity refuses a CUE definition whose authored labels,
// annotations or key conflict with the identity FromCUE derives. Admission
// applies some of these rules: crate and apiVersion are set together, the
// crate is a DNS-1123 label and apiVersion a crate line, and a definition
// outside any crate may carry only the name label. The rest are stricter than
// admission, since FromCUE writes the identity itself: a crate-backed
// definition is keyed by its short name and authors none of the identity keys,
// even ones that agree.
func checkAuthoredIdentity(key string, spec map[string]interface{}, labels, annotations map[string]string) error {
	crate, apiVersion := crateIdentity(spec)
	switch {
	case crate != "" && apiVersion == "":
		return fmt.Errorf("attributes.crate is set but attributes.apiVersion is empty: set both or neither")
	case crate == "" && apiVersion != "":
		return fmt.Errorf("attributes.apiVersion is set but attributes.crate is empty: set both or neither")
	case crate == "":
		for _, k := range []string{naming.LabelCrateKey, naming.LabelAPIVersionKey} {
			if _, ok := labels[k]; ok {
				return fmt.Errorf("label %s is set but spec.crate is empty", k)
			}
		}
		if _, ok := annotations[naming.AnnoFullNameKey]; ok {
			return fmt.Errorf("annotation %s is set but spec.crate is empty", naming.AnnoFullNameKey)
		}
		return nil
	}
	if errs := validation.IsDNS1123Label(crate); len(errs) != 0 {
		return fmt.Errorf("attributes.crate %q is not a valid DNS-1123 label: %s", crate, strings.Join(errs, ","))
	}
	if !naming.IsValidAPIVersion(apiVersion) {
		return fmt.Errorf("attributes.apiVersion %q is not a valid crate apiVersion: it must match %s", apiVersion, naming.APIVersionPattern())
	}
	for _, m := range []map[string]string{labels, annotations} {
		for k := range m {
			if naming.IsIdentityKey(k) {
				return fmt.Errorf("%s is derived from the key and attributes (crate, apiVersion); remove it and key the definition by its short name", k)
			}
		}
	}
	if prefix := crate + "-" + apiVersion + "-"; strings.HasPrefix(key, prefix) {
		return fmt.Errorf("key %q already carries the %q prefix the installed name adds; key the definition by its short name", key, prefix)
	}
	return nil
}

// cueKey is the key a definition is written under in CUE: the short name for
// a crate-backed definition, the object name otherwise.
func (def *Definition) cueKey() string {
	spec, _ := def.Object["spec"].(map[string]interface{})
	crate, apiVersion := crateIdentity(spec)
	if crate == "" || apiVersion == "" {
		return def.GetName()
	}
	if short, err := naming.CheckStamp(stampOf(def)); err == nil {
		return short
	}
	return def.GetName()
}

func stampOf(def *Definition) naming.Stamp {
	return stampOfObject(&def.Unstructured)
}

func stampOfObject(obj *unstructured.Unstructured) naming.Stamp {
	spec, _ := obj.Object["spec"].(map[string]interface{})
	crate, apiVersion := crateIdentity(spec)
	return naming.StampFrom(crate, apiVersion, obj.GetName(), obj.GetLabels(), obj.GetAnnotations())
}

// CrateReference returns the crate/v<N>/name reference an Application names a
// crate-backed definition by. ok is false for a definition outside any crate
// and for one whose identity does not agree with itself.
func CrateReference(obj *unstructured.Unstructured) (ref string, ok bool) {
	return naming.ReferenceOf(stampOfObject(obj))
}
