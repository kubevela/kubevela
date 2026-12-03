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
	"slices"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

// stampReplaces writes the labels and annotation for the names a CUE
// definition's `replaces` lists, in place of any it carried before. key is
// the definition's CUE key: its name, or its short name in a crate. The keys
// are derived from `replaces` alone, so authoring one is refused. A definition
// that states its crate cannot replace its own reference; one that does not
// may yet be installed by a crate, under a reference of its own, so its key
// is no refusal here and the definition webhook judges the installed object.
func stampReplaces(key string, spec map[string]interface{}, replaces []string, labels, annotations, authoredLabels, authoredAnnotations map[string]string) error {
	for _, m := range []map[string]string{authoredLabels, authoredAnnotations} {
		for k := range m {
			if naming.IsReplacesKey(k) {
				return fmt.Errorf("%s is derived from replaces; remove it and write replaces: [\"<old name>\"]", k)
			}
		}
	}
	for k := range labels {
		if naming.IsReplacesKey(k) {
			delete(labels, k)
		}
	}
	delete(annotations, naming.AnnoReplacesKey)

	if crate, apiVersion := crateIdentity(spec); crate != "" && apiVersion != "" {
		if own := naming.Reference(crate, apiVersion, key); slices.Contains(replaces, own) {
			return fmt.Errorf("%s replaces itself: replaces lists the older names Applications move from", own)
		}
	}
	stamped, value, err := naming.ReplacesStamp(replaces)
	if err != nil {
		return err
	}
	for k, v := range stamped {
		labels[k] = v
	}
	if value != "" {
		annotations[naming.AnnoReplacesKey] = value
	}
	return nil
}
