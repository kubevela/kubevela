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

package utils

import (
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// SameParentSelection reports whether an update keeps the annotation that picks the parent
// revision an extends chain resolves to (app.oam.dev/autoUpdate, read by the definition
// fetchers). A definition whose spec is unchanged but whose parent selection changed is
// validated as a spec change.
func SameParentSelection(old, obj client.Object) bool {
	return old.GetAnnotations()[oam.AnnotationAutoUpdate] == obj.GetAnnotations()[oam.AnnotationAutoUpdate]
}

// AddonMarkerRemoved reports whether an update takes away what made a definition an addon's
// (IsAddonDefinition), which exempted it from ValidateOutputResourcesExist.
func AddonMarkerRemoved(old, obj client.Object) bool {
	return IsAddonDefinition(old) && !IsAddonDefinition(obj)
}

// CheckOutputResourcesOnAddonMarkerRemoval runs ValidateOutputResourcesExist on a metadata-only
// update that removes the addon marker, the one metadata change that check depends on. Only
// then: an ordinary relabel must not be refused because a CRD went away after admission. The
// check only parses the template, so nothing is evaluated.
func CheckOutputResourcesOnAddonMarkerRemoval(old, obj client.Object, template string, kind upgrade.DefinitionKind, mapper meta.RESTMapper) error {
	if !AddonMarkerRemoved(old, obj) {
		return nil
	}
	if *upgrade.EnableCUEVersionCompatibility {
		template, _ = upgrade.EnsureCueVersionCompatibility(template, obj.GetName(), kind, upgrade.TemplateAreaMain)
	}
	return ValidateOutputResourcesExist(template, mapper, obj)
}
