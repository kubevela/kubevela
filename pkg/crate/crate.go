/*
Copyright 2021 The KubeVela Authors.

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

// Package crate implements the on-disk crate package format: a parser
// that reads a crate source tree into a validated Crate model, shared
// by vela crate publish, the registry fetch, and vela crate deploy.
package crate

import (
	"cuelang.org/go/cue"

	"github.com/oam-dev/kubevela/pkg/cue/condition"
)

// Line is one API line of a crate: its version identity, the auxiliary objects
// backing it, and its rendered ComponentDefinitions.
type Line struct {
	// APIVersion is the API line identifier, e.g. "v1", "v1beta1".
	APIVersion string
	// Enabled says whether this line installs. A literal enabled in
	// v<N>/_version.cue sets it when parsed, and absent means true. An
	// expression sets it when Decide runs, together with the installer's
	// selection. The render service installs every enabled line.
	Enabled bool
	// Condition is v<N>/_version.cue's enabled when it is an expression, nil
	// when it is a literal or absent.
	Condition *condition.File
	// Placement is the line default read from the placement field in
	// v<N>/_version.cue. The value is hub or runtime. Empty means the line
	// sets no default. An object annotation resource.oam.dev/placement wins
	// over it. A file in v<N>/auxiliary/hub/ is stamped hub when it has no
	// annotation of its own, so the folder beats this default. It applies
	// to the line's auxiliary objects. Definitions stay on the hub.
	Placement string
	// Requirements are v<N>/_version.cue's system block.
	Requirements Requirements
	// Auxiliary holds the objects read from v<N>/auxiliary/, in filename order
	// (and document order within a multi-document file).
	// Empty for a line that ships no auxiliary/.
	Auxiliary []map[string]interface{}
	// KStatus is how the line's auxiliary tier is judged healthy: the
	// kstatus block of v<N>/_version.cue and the objects marked
	// +kstatus=exclude under v<N>/auxiliary/.
	KStatus TierKStatus
	// Definitions are the rendered ComponentDefinitions (or other
	// X-Definitions) under v<N>/definitions/, in sorted filename order. A
	// render that resolves the line's Source appends the module's after them.
	Definitions []map[string]interface{}
	// Source is the published definition module v<N>/_version.cue's source
	// names, nil when the line ships its definitions as files only.
	Source *Source
	// GoPackage is the line's directory when it is a defkit Go package, in a
	// DefKit crate. Its definitions come from compiling it (ResolveDefKit),
	// after the line's own definitions/ files.
	GoPackage string
}

// Source names a published package in a configured registry: a definition
// module a line installs as its own definitions, or the crate itself.
type Source struct {
	// Name is the package's name, the repository it is published under.
	Name string `json:"name"`
	// Version is an exact version or a semver range. Once fetched it is the
	// exact version that was read.
	Version string `json:"version"`
	// Registry is the named registry the package is fetched from. Empty means
	// the default: for a module, the registry the crate itself came from.
	Registry string `json:"registry,omitempty"`
	// Range is the range Version was resolved from, empty for an exact version.
	Range string `json:"range,omitempty"`
	// Revision is the registry revision the package was read at: an OCI tag and
	// digest, or a git commit. It stays empty when the registry cannot report one.
	Revision string `json:"revision,omitempty"`
}

// Crate is a parsed crate source tree: its identity, crate-wide auxiliary
// objects, and its API lines keyed by apiVersion.
type Crate struct {
	// Name is the crate identity, read from _crate.cue's top-level crate
	// field.
	Name string
	// Version is the crate's own semver, read from _crate.cue's top-level
	// version field. It is the tag vela crate publish uses for the artifact.
	Version string
	// Type is _crate.cue's type, TypeCUE when it sets none.
	Type string
	// DefKit is a DefKit crate's source, what compiling its Go lines reads.
	// Nil for a CUE crate.
	DefKit *DefKitSource
	// Placement is the crate default read from the placement field in
	// _crate.cue. The value is hub or runtime. Empty means the crate sets
	// no default. A line default wins over it, and an object annotation
	// resource.oam.dev/placement wins over both. A file in auxiliary/hub/
	// is stamped hub when it has no annotation of its own, so the folder
	// beats this default. Absent means runtime.
	Placement string
	// FromPolicy is runtimeClusters.fromPolicy in _crate.cue: the topology policy
	// of the addon bundling the crate inline that its runtime objects follow.
	// Empty means the crate names none. A published crate cannot set it.
	FromPolicy string
	// Warnings are non-fatal findings from the source tree, such as an
	// unrecognized folder under auxiliary/ or an object in hub/ whose own
	// annotation says runtime. vela crate publish prints them. An
	// unrecognized folder is skipped. The object's annotation wins over the
	// folder.
	Warnings []string
	// Auxiliary holds the objects read from the crate-level auxiliary/, in
	// filename order (and document order within a multi-document file). Empty
	// for infra-less crate that ships no crate-level auxiliary/.
	Auxiliary []map[string]interface{}
	// KStatus is how the crate-level auxiliary tier is judged healthy: the
	// kstatus block of _crate.cue and the objects marked +kstatus=exclude
	// under auxiliary/.
	KStatus TierKStatus
	// Lines are the crate's API lines, keyed by APIVersion.
	Lines map[string]Line
	// Origin is where a fetched crate was read from, nil for a crate parsed
	// from files.
	Origin *Source
	// Parameters is the schema of _crate.cue's parameter field, nil when the
	// crate takes none. Its enabled conditions may read only these paths.
	Parameters *cue.Value
	// Condition is _crate.cue's enabled when it is an expression. A false
	// crate-level enabled switches every line off.
	Condition *condition.File
	// Requirements are _crate.cue's system block.
	Requirements Requirements
	// Disabled is a literal enabled: false in _crate.cue.
	Disabled bool
	// decided records that Decide has run.
	decided bool
}

// NeedsDecide reports whether the crate has an enabled condition that Decide
// has not yet evaluated.
func (c *Crate) NeedsDecide() bool {
	if c.decided {
		return false
	}
	if c.Condition != nil {
		return true
	}
	for _, l := range c.Lines {
		if l.Condition != nil {
			return true
		}
	}
	return false
}

// WithoutAuxiliary returns a copy of c with no auxiliary objects, its own or
// any line's, so it installs only definitions. c is left as it is, since a
// fetched crate is shared.
func WithoutAuxiliary(c *Crate) *Crate {
	out := *c
	out.Auxiliary = nil
	out.Lines = make(map[string]Line, len(c.Lines))
	for v, l := range c.Lines {
		l.Auxiliary = nil
		out.Lines[v] = l
	}
	return &out
}
