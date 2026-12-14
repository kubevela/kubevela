/*
Copyright 2025 The KubeVela Authors.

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

package config

import (
	"github.com/spf13/pflag"

	"github.com/oam-dev/kubevela/pkg/oam"
)

// OAMConfig contains OAM-specific configuration.
type OAMConfig struct {
	SystemDefinitionNamespace    string
	LegacyDefinitionRevisionPins bool
	AllowCrateRevisionPins       bool
}

// NewOAMConfig creates a new OAMConfig with defaults.
func NewOAMConfig() *OAMConfig {
	return &OAMConfig{
		SystemDefinitionNamespace: "vela-system",
	}
}

// AddFlags registers OAM configuration flags.
func (c *OAMConfig) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&c.SystemDefinitionNamespace,
		"system-definition-namespace",
		c.SystemDefinitionNamespace,
		"Define the namespace of the system-level definition")
	fs.BoolVar(&c.LegacyDefinitionRevisionPins,
		"legacy-definition-revision-pins",
		c.LegacyDefinitionRevisionPins,
		"Whether <name>@v<n> on a definition that sets spec.version keeps "+
			"its earlier reading, the revision named <name>-v<n> where one exists, and a version range only for an "+
			"auto-updating application. When false, @v on such a definition always names a version: @v1.2.3 that "+
			"version, @v1 or @v1.2 the highest release they cover.")
	_ = fs.MarkDeprecated("legacy-definition-revision-pins",
		"it is a migration aid and will be removed; pin a release with <name>@v<version> instead")
	fs.BoolVar(&c.AllowCrateRevisionPins,
		"allow-crate-revision-pins",
		c.AllowCrateRevisionPins,
		"Whether a crate type, <crate>/<line>/<name>, may pin a revision with @v<n>. When false, such a type is "+
			"refused, including in an Application that already uses one: the line pins the API, and the Application "+
			"that installs the crate sets its version.")
}

// SyncToOAMGlobals syncs the parsed configuration values to OAM package global variables.
// This should be called after flag parsing to ensure the OAM runtime uses the configured values.
//
// NOTE: This method exists for backward compatibility with legacy code that depends on global
// variables in the oam package. Ideally, configuration should be injected rather than using globals.
//
// The flow is: CLI flags -> OAMConfig struct fields -> oam globals (via this method)
func (c *OAMConfig) SyncToOAMGlobals() {
	oam.SystemDefinitionNamespace = c.SystemDefinitionNamespace
	oam.LegacyDefinitionRevisionPins = c.LegacyDefinitionRevisionPins
	oam.AllowCrateRevisionPins = c.AllowCrateRevisionPins
}
