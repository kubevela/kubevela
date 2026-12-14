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

package oam

var (
	// SystemDefinitionNamespace global value for controller and webhook system-level namespace
	SystemDefinitionNamespace = "vela-system"
	// LegacyDefinitionRevisionPins is whether "<type>@v<n>" keeps its earlier reading on a definition
	// that sets spec.version: the revision named <type>-v<n> where one exists, and a version range
	// only for an auto-updating Application.
	//
	// Deprecated: a migration aid, to be removed; pin a release with @v<version> instead.
	LegacyDefinitionRevisionPins = false
	// AllowCrateRevisionPins is whether a crate type, "<crate>/<line>/<name>", may pin a revision
	// with "@v<n>". The line pins the API and the installing Application the crate's version.
	AllowCrateRevisionPins = false
	// ApplicationDefaultAutoUpdate is whether apps without the app.oam.dev/autoUpdate annotation
	// follow new definition revisions. An app pinned with app.oam.dev/publishVersion does not.
	ApplicationDefaultAutoUpdate = false

	// ApplicationControllerName means the controller is application
	ApplicationControllerName = "vela-core"
)
