import "vela/test"

_rendered: $returns: application: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	metadata: {
		name:      "crate-widget"
		namespace: "vela-system"
	}
}

"the crate Application is the output": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "team-a"
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: {
		output: {kind: "Application", metadata: name: "crate-widget"}
		calls: "vela/crate": "#Render": [{$params: {
			crate:     "widget"
			registry:  ""
			namespace: "team-a"
			version:   ""
		}}]
	}
}

"parameters pass through to crate render": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "ignored"
		namespace: "team-a"
	}
	parameter: {
		crate:    "widget-kit"
		registry: "internal"
		version:  "1.2.3"
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: {
		crate:     "widget-kit"
		registry:  "internal"
		namespace: "team-a"
		version:   "1.2.3"
	}}]
}

"an owned addon Application installs into the recorded namespace": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "vela-system"
		appLabels: "addons.oam.dev/name":                   "tenant-widgets"
		appAnnotations: "crates.oam.dev/install-namespace": "kit-tenant"
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: namespace: "kit-tenant", ...}]
}

"the recorded namespace is ignored on a user Application": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "team-a"
		appAnnotations: "crates.oam.dev/install-namespace": "elsewhere"
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: namespace: "team-a", ...}]
}

"runtimeClusters clusters pass through to crate render": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "team-a"
	}
	parameter: runtimeClusters: {
		clusters: ["spoke"]
		allowEmpty: true
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: runtimeClusters: {
		clusters: ["spoke"]
		allowEmpty: true
	}, ...
	}]
}

// 1.12.0-alpha.3 stored the clusters as placement, still read until v1.13:
// the provider takes it as runtimeClusters.
"the alpha.3 placement passes through to crate render": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "team-a"
	}
	parameter: placement: clusterLabelSelector: tier: "runtime"
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: placement: clusterLabelSelector: tier: "runtime", ...}]
}

"the alpha.3 placement clusters pass through to crate render": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "team-a"
	}
	parameter: placement: {
		clusters: ["spoke"]
		allowEmpty: true
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: placement: {
		clusters: ["spoke"]
		allowEmpty: true
	}, ...
	}]
}

// The crate provider rejects an empty runtimeClusters and one that sets both
// fields. The template hands either one to the provider unchanged.
"an empty runtimeClusters reaches the provider unchanged": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "team-a"
	}
	parameter: runtimeClusters: {}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: runtimeClusters: {}, ...}]
}

"clusters and a selector together reach the provider unchanged": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "team-a"
	}
	parameter: runtimeClusters: {
		clusters: ["spoke"]
		clusterLabelSelector: tier: "runtime"
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: runtimeClusters: {
		clusters: ["spoke"]
		clusterLabelSelector: tier: "runtime"
	}, ...
	}]
}

"a namespace property is refused": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "widget"
		namespace: "team-a"
	}
	parameter: namespace: "acme-system"
	mocks: "vela/crate": "#Render": _rendered
	expect: error: =~"namespace is no longer accepted"
}

"the crate's parameters and line selection pass through": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "crossplane"
		namespace: "team-a"
	}
	parameter: {
		parameters: major: 2
		skipLines: ["v1"]
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: {
		parameters: major: 2
		skipLines: ["v1"]
		...
	}}]
}

"onlyLines passes through": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "crossplane"
		namespace: "team-a"
	}
	parameter: onlyLines: ["v2"]
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: {
		onlyLines: ["v2"]
		...
	}}]
}

"a line in skipLines must be a string": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "crossplane"
		namespace: "team-a"
	}
	parameter: skipLines: [false]
	mocks: "vela/crate": "#Render": _rendered
	expect: error: =~"skipLines"
}

// The provider refuses the branch-only lines map, naming onlyLines and
// skipLines; the template hands it over unchanged.
"a lines map reaches the provider unchanged": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "crossplane"
		namespace: "team-a"
	}
	parameter: lines: v1:           false
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: {
		lines: v1: false
		...
	}}]
}

"a line kept deprecated passes through": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "crossplane"
		namespace: "team-a"
	}
	parameter: {
		skipLines: ["v2"]
		deprecatedLines: v1: "addon:crossplane@2.0.8"
	}
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: {
		skipLines: ["v2"]
		deprecatedLines: v1: "addon:crossplane@2.0.8"
		...
	}}]
}

"leaving out the auxiliary resources passes through": test.#ComponentRender & {
	definition: "crate"
	context: {
		name:      "crossplane"
		namespace: "team-a"
	}
	parameter: auxiliary: false
	mocks: "vela/crate": "#Render": _rendered
	expect: calls: "vela/crate": "#Render": [{$params: {
		auxiliary: false
		...
	}}]
}
