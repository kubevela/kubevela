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

package oam

const (
	// LabelDefinitionDeprecated marks a definition deprecated: a new use of it
	// is refused unless the Application opts in with AnnotationAllowDeprecated.
	LabelDefinitionDeprecated = "definition.oam.dev/deprecated"
	// LabelDefinitionDeprecatedCustom is the older spelling of
	// LabelDefinitionDeprecated, read as the same mark.
	LabelDefinitionDeprecatedCustom = "custom.definition.oam.dev/deprecated"
	// LabelDefinitionPermitDeprecatedUsage admits a new use of a deprecated
	// definition with a warning, without the Application opting in.
	LabelDefinitionPermitDeprecatedUsage = "definition.oam.dev/permit-deprecated-usage"
	// LabelDefinitionRetired marks a definition retired: no new use is
	// admitted, and an Application already using it stops reconciling.
	LabelDefinitionRetired = "definition.oam.dev/retired"
)

// DefinitionLifecycle is what a definition's marks say of its use.
type DefinitionLifecycle struct {
	Deprecated bool
	// Permitted admits a new use of a deprecated definition.
	Permitted bool
	Retired   bool
	// By is the <addon>@<version> that deprecated it, if an addon did.
	By string
}

// LifecycleOf reads a definition's lifecycle from its labels and
// annotations.
func LifecycleOf(labels, annotations map[string]string) DefinitionLifecycle {
	l := DefinitionLifecycle{
		By:      annotations[AnnotationAddonDeprecatedBy],
		Retired: labels[LabelDefinitionRetired] == "true",
	}
	l.Deprecated = l.By != "" || labels[LabelDefinitionDeprecated] == "true" || labels[LabelDefinitionDeprecatedCustom] == "true"
	l.Permitted = l.Deprecated && labels[LabelDefinitionPermitDeprecatedUsage] == "true"
	return l
}
