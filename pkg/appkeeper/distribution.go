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

package appkeeper

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
)

// copyMarks are the labels a config distribution's copy carries that tie it to the
// distribution's component and to the Config it was copied from.
var copyMarks = []string{oam.LabelAppComponent, types.LabelConfigCatalog, types.LabelConfigType}

// takesOverReleasedCopy returns, for a config distribution, whether it may take over existing
// by applying manifest, one of its copies: existing must be a Secret of the copy's name that
// nobody owns and that carries the same copy marks, with the component being this
// distribution's. A deleted distribution leaves exactly that behind once its copies are
// released, since garbage collection releases them rather than deleting them. It returns nil
// for any other Application.
func takesOverReleasedCopy(app *v1beta1.Application) func(manifest *unstructured.Unstructured, existing client.Object) bool {
	if app.GetLabels()[types.LabelConfigCatalog] != types.CatalogConfigDistribution {
		return nil
	}
	return func(manifest *unstructured.Unstructured, existing client.Object) bool {
		if manifest.GetAPIVersion() != "v1" || manifest.GetKind() != "Secret" || existing.GetName() != manifest.GetName() {
			return false
		}
		labels, want := existing.GetLabels(), manifest.GetLabels()
		if resourcetracker.HasAnyOwnerLabel(labels) || labels[oam.LabelAppName] != "" || want[oam.LabelAppComponent] != app.Name {
			return false
		}
		for _, key := range copyMarks {
			if labels[key] != want[key] {
				return false
			}
		}
		return true
	}
}
