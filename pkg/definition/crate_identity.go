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

// refuseIdentityKey rejects a label or annotation that is derived from the
// definition's key and attributes, so an old-style definition keyed by its
// installed name fails loudly instead of being prefixed twice.
func refuseIdentityKey(key string) error {
	if naming.IsIdentityKey(key) {
		return fmt.Errorf("%s is derived from the key and attributes (crate, apiVersion); remove it and key the definition by its short name", key)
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
	spec, _ := def.Object["spec"].(map[string]interface{})
	crate, apiVersion := crateIdentity(spec)
	return naming.StampFrom(crate, apiVersion, def.GetName(), def.GetLabels(), def.GetAnnotations())
}
