import "vela/test"

_addon: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	metadata: {name: "addon-fluxcd", namespace: "vela-system", labels: "addons.oam.dev/name": "fluxcd"}
	spec: components: []
	_phase: *"running" | string
	status: status: _phase
}

"a running addon": test.#SourceExec & {
	definition: "vela-addon"
	context: appNamespace: "vela-system"
	parameter: {name: "fluxcd", namespace: "vela-system"}
	resources: [_addon]
	expect: {
		output: {installed: true, running: true, app: "addon-fluxcd", namespace: "vela-system"}
		calls: "vela/kube": "#List": [{$params: filter: {namespace: "vela-system", matchingLabels: "addons.oam.dev/name": "fluxcd"}}]
	}
}

"an installed addon that is not running": test.#SourceExec & {
	definition: "vela-addon"
	context: appNamespace: "vela-system"
	parameter: {name: "fluxcd", namespace: "vela-system"}
	resources: [_addon & {_phase: "workflowSuspending"}]
	expect: output: {installed: true, running: false, app: "addon-fluxcd"}
}

"an addon that is not installed": test.#SourceExec & {
	definition: "vela-addon"
	context: appNamespace: "vela-system"
	parameter: {name: "fluxcd", namespace: "vela-system"}
	expect: output: {installed: false, running: false, app: ""}
}

"reads vela-system by default": test.#SourceExec & {
	definition: "vela-addon"
	context: appNamespace: "vela-system"
	parameter: name:       "fluxcd"
	resources: [_addon]
	expect: output: {installed: true, namespace: "vela-system"}
}

"caches for a minute, failing rather than serving stale": test.#SourceExec & {
	definition: "vela-addon"
	context: appNamespace: "vela-system"
	parameter: {name: "fluxcd", namespace: "vela-system"}
	expect: storage: {ttl: "1m", onStaleFailure: "fail", keyInputs: []}
}

// Addon Applications live in vela-system, which an Application elsewhere may
// read only where vela-system grants it.
"a tenant Application is refused without vela-system's read grant": test.#SourceExec & {
	definition: "vela-addon"
	context: appNamespace: "team-a"
	parameter: name:       "fluxcd"
	resources: [_addon]
	expect: error: =~"SourceDefinition vela-addon.* may not read list Application.core.oam.dev in namespace vela-system.*definition.oam.dev/readable-from"
}

"a tenant Application reads it where the addon namespace grants it": test.#SourceExec & {
	definition: "vela-addon"
	context: appNamespace: "team-a"
	parameter: {name: "fluxcd", namespace: "addons"}
	resources: [{
		apiVersion: "v1"
		kind:       "Namespace"
		metadata: {name: "addons", annotations: "definition.oam.dev/readable-from": "team-a"}
	}, {
		apiVersion: "core.oam.dev/v1beta1"
		kind:       "Application"
		metadata: {name: "addon-fluxcd", namespace: "addons", labels: "addons.oam.dev/name": "fluxcd"}
		spec: components: []
		status: status: "running"
	}]
	expect: output: {installed: true, running: true, app: "addon-fluxcd", namespace: "addons"}
}
