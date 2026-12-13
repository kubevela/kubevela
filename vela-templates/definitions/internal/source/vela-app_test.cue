import "vela/test"

_shop: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	metadata: name: "shop"
	spec: components: []
	status: {
		status: "running"
		latestRevision: {name: "shop-v3", revision: 3, revisionHash: "abc123"}
		workflow: {mode: "DAG-DAG", status: "succeeded", suspend: false, terminated: false, finished: true, message: "", appRevision: "shop-v3", startTime: "2026-09-27T10:00:00Z"}
		services: _services
	}
	_services: *[
		{name: "web", namespace: "default", healthy: true},
		{name: "web", cluster: "eu", namespace: "shop", healthy: false, message: "0/2 ready"},
		{name: "worker", namespace: "default", healthy: true},
	] | [...]
}

"summarises the Application in the source's namespace": test.#SourceExec & {
	definition: "vela-app"
	parameter: name: "shop"
	resources: [_shop]
	expect: output: {
		name:     "shop"
		phase:    "running"
		revision: "shop-v3"
		// One unhealthy placement makes the Application unhealthy.
		healthy: false
		workflow: {phase: "succeeded", finished: true}
		components: ["web", "worker"]
		clusters: ["local", "eu"]
		services: {
			web: {
				healthy: false
				clusters: {
					local: {healthy: true, namespace: "default"}
					eu: {healthy: false, message: "0/2 ready", namespace: "shop"}
				}
			}
			worker: healthy: true
		}
	}
}

// Reads outside the consuming Application's namespace need the target
// namespace to grant it read access (definition.oam.dev/readable-from).
"reads another namespace that grants it": test.#SourceExec & {
	definition: "vela-app"
	context: appNamespace: "vela-app-reader"
	parameter: {name: "shop", namespace: "vela-app-granting"}
	resources: [{
		apiVersion: "v1"
		kind:       "Namespace"
		metadata: {
			name: "vela-app-granting"
			annotations: "definition.oam.dev/readable-from": "vela-app-reader"
		}
	}, _shop & {metadata: namespace: "vela-app-granting"}]
	expect: {
		output: namespace: "vela-app-granting"
		calls: "vela/kube": "#Get": [{$params: resource: metadata: namespace: "vela-app-granting"}]
	}
}

"does not read another namespace that grants nothing": test.#SourceExec & {
	definition: "vela-app"
	context: appNamespace: "vela-app-reader"
	parameter: {name: "shop", namespace: "vela-app-closed"}
	resources: [_shop & {metadata: namespace: "vela-app-closed"}]
	expect: error: message: =~"definition.oam.dev/readable-from"
}

"an Application with no services is not healthy": test.#SourceExec & {
	definition: "vela-app"
	parameter: name: "shop"
	resources: [_shop & {_services: []}]
	expect: output: {healthy: false, components: [], clusters: []}
}

"a missing Application fails the source": test.#SourceExec & {
	definition: "vela-app"
	parameter: name: "absent"
	expect: error:   =~"not found"
}

"caches per namespace for a minute, never serving stale": test.#SourceExec & {
	definition: "vela-app"
	parameter: name: "shop"
	resources: [_shop]
	expect: storage: {ttl: "1m", onStaleFailure: "fail", keyInputs: ["appNamespace"]}
}

"reports the lines an installed crate decided": test.#SourceExec & {
	definition: "vela-app"
	context: appNamespace: "vela-system"
	parameter: {name: "crate-crossplane", namespace: "vela-system"}
	resources: [{
		apiVersion: "core.oam.dev/v1beta1"
		kind:       "Application"
		metadata: {
			name:      "crate-crossplane"
			namespace: "vela-system"
			labels: "definition.oam.dev/crate": "crossplane"
			annotations: {
				"crates.oam.dev/version": "1.0.0"
				"crates.oam.dev/lines":   #"{"v1":false,"v2":true}"#
			}
		}
		spec: components: []
		status: {status: "running", services: [{name: "crossplane-v2-defs", namespace: "vela-system", healthy: true}]}
	}]
	expect: output: crate: {name: "crossplane", version: "1.0.0", lines: {v1: false, v2: true}}
}

"reports the module each installed line was read from": test.#SourceExec & {
	definition: "vela-app"
	context: appNamespace: "vela-system"
	parameter: {name: "crate-kit", namespace: "vela-system"}
	resources: [{
		apiVersion: "core.oam.dev/v1beta1"
		kind:       "Application"
		metadata: {
			name:      "crate-kit"
			namespace: "vela-system"
			labels: "definition.oam.dev/crate": "kit"
			annotations: {
				"crates.oam.dev/version":      "1.0.0"
				"crates.oam.dev/lines":        #"{"v1":true,"v2":true}"#
				"crates.oam.dev/line-sources": #"{"v2":{"name":"kit-defs","version":"2.3.0","revision":"2.3.0@sha256:abc"}}"#
			}
		}
		spec: components: []
		status: {status: "running", services: [{name: "kit-v2-defs", namespace: "vela-system", healthy: true}]}
	}]
	expect: output: crate: {name: "kit", lineSources: v2: {name: "kit-defs", version: "2.3.0", revision: "2.3.0@sha256:abc"}}
}

"a crate whose lines name no module reports no line sources": test.#SourceExec & {
	definition: "vela-app"
	context: appNamespace: "vela-system"
	parameter: {name: "crate-crossplane", namespace: "vela-system"}
	resources: [{
		apiVersion: "core.oam.dev/v1beta1"
		kind:       "Application"
		metadata: {
			name:      "crate-crossplane"
			namespace: "vela-system"
			labels: "definition.oam.dev/crate":  "crossplane"
			annotations: "crates.oam.dev/lines": #"{"v1":true}"#
		}
		spec: components: []
	}]
	expect: output: crate: {name: "crossplane", lineSources: {}}
}

"reads the version an alpha.3 crate Application recorded": test.#SourceExec & {
	definition: "vela-app"
	context: appNamespace: "vela-system"
	parameter: {name: "crate-crossplane", namespace: "vela-system"}
	resources: [{
		apiVersion: "core.oam.dev/v1beta1"
		kind:       "Application"
		metadata: {
			name:      "crate-crossplane"
			namespace: "vela-system"
			labels: "definition.oam.dev/crate":              "crossplane"
			annotations: "definition.oam.dev/crate-version": "1.0.0"
		}
		spec: components: []
	}]
	expect: output: crate: {name: "crossplane", version: "1.0.0"}
}

"an Application that is not a crate has no crate": test.#SourceExec & {
	definition: "vela-app"
	parameter: name: "shop"
	resources: [_shop]
	expect: output: crate?: _|_
}

"reports where the crate was read and the range it was resolved from": test.#SourceExec & {
	definition: "vela-app"
	context: appNamespace: "vela-system"
	parameter: {name: "crate-s3", namespace: "vela-system"}
	resources: [{
		apiVersion: "core.oam.dev/v1beta1"
		kind:       "Application"
		metadata: {
			name:      "crate-s3"
			namespace: "vela-system"
			labels: "definition.oam.dev/crate": "s3"
			annotations: {
				"crates.oam.dev/version":      "1.2.3"
				"crates.oam.dev/lines":        #"{"v1":true}"#
				"crates.oam.dev/origin":       #"{"name":"s3","version":"1.2.3","registry":"catalog","range":"~1.2.0","revision":"1.2.3@sha256:abc"}"#
				"crates.oam.dev/line-sources": #"{"v1":{"name":"s3-defs","version":"1.0.4","range":"~1.0.0","revision":"1.0.4@sha256:def"}}"#
			}
		}
		spec: components: []
	}]
	expect: output: crate: {
		name:    "s3"
		version: "1.2.3"
		origin: {name: "s3", version: "1.2.3", registry: "catalog", range: "~1.2.0", revision: "1.2.3@sha256:abc"}
		lineSources: v1: {name: "s3-defs", version: "1.0.4", range: "~1.0.0", revision: "1.0.4@sha256:def"}
	}
}

// Without a namespace parameter the consumer's own Application namespace is read, not the
// namespace its component is placed in.
"defaults to the Application's namespace, not where a component is placed": test.#SourceExec & {
	definition: "vela-app"
	context: {namespace: "kube-system", appNamespace: "team-a"}
	parameter: name: "shop"
	resources: [_shop & {metadata: namespace: "team-a"}]
	expect: calls: "vela/kube": "#Get": [{$params: resource: metadata: namespace: "team-a"}]
}
