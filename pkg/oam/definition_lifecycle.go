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

import "strings"

const (
	// LabelDefinitionDeprecated marks a definition deprecated: a new use of it
	// is refused unless the Application opts in with AnnotationAllowDeprecated.
	LabelDefinitionDeprecated = "definition.oam.dev/deprecated"
	// LabelDefinitionDeprecatedCustom is the older mark, which only ever
	// warned: alone, it admits a new use with a warning.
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
	// By is what deprecated it, addon:<addon>@<version> or
	// crate:<crate>@<version>, if an addon or a crate did.
	By string
}

// DeprecatedByAddon is the deprecated-by value of an addon version.
func DeprecatedByAddon(name, version string) string {
	return "addon:" + name + "@" + version
}

// DeprecatedByCrate is the deprecated-by value of a crate version.
func DeprecatedByCrate(name, version string) string {
	return "crate:" + name + "@" + version
}

// ByText is By as a person reads it: "addon kit@1.0.0".
func (l DefinitionLifecycle) ByText() string {
	if kind, ref, ok := strings.Cut(l.By, ":"); ok {
		return kind + " " + ref
	}
	return l.By
}

// LifecycleOf reads a definition's lifecycle from its labels and
// annotations.
func LifecycleOf(labels, annotations map[string]string) DefinitionLifecycle {
	l := DefinitionLifecycle{
		By:      annotations[AnnotationDefinitionDeprecatedBy],
		Retired: labels[LabelDefinitionRetired] == "true",
	}
	refuses := l.By != "" || labels[LabelDefinitionDeprecated] == "true"
	l.Deprecated = refuses || labels[LabelDefinitionDeprecatedCustom] == "true"
	l.Permitted = l.Deprecated && (!refuses || labels[LabelDefinitionPermitDeprecatedUsage] == "true")
	return l
}
