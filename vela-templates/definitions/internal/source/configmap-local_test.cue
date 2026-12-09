import "vela/test"

_settings: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "settings", data: {tier: "gold", region: "eu"}}

"reads the ConfigMap's data from the Application's namespace": test.#SourceExec & {
	definition: "configmap-local"
	parameter: name: "settings"
	resources: [_settings]
	expect: {
		output: {
			data: {tier: "gold", region: "eu"} @exact()
		}
		calls: "vela/kube": "#Get": [{$params: {cluster: "local", resource: {kind: "ConfigMap", metadata: name: "settings"}}}]
	}
}

"follows the Application's namespace": test.#SourceExec & {
	definition: "configmap-local"
	context: appNamespace: "team-a"
	parameter: name:       "settings"
	resources: [_settings & {metadata: namespace: "team-a"}]
	expect: calls: "vela/kube": "#Get": [{$params: resource: metadata: namespace: "team-a"}]
}

"a missing ConfigMap fails the source": test.#SourceExec & {
	definition: "configmap-local"
	parameter: name: "absent"
	expect: error:   =~"not found"
}

"caches per cluster and namespace, for five minutes, serving stale on failure": test.#SourceExec & {
	definition: "configmap-local"
	parameter: name: "settings"
	resources: [_settings]
	expect: storage: {ttl: "5m", onStaleFailure: "use-stale", keyInputs: ["cluster", "namespace", "appNamespace"]}
}

// A component placed in another namespace (a topology policy, or apply-component's namespace)
// still reads its own Application's namespace: the read runs as the controller, so the
// placement namespace would reach ConfigMaps the Application's users may not read.
"reads the Application's namespace, not where a component is placed": test.#SourceExec & {
	definition: "configmap-local"
	context: {namespace: "kube-system", appNamespace: "team-a"}
	parameter: name: "settings"
	resources: [_settings & {metadata: namespace: "team-a"}]
	expect: {
		output: data: {tier: "gold", region: "eu"}
		calls: "vela/kube": "#Get": [{$params: resource: metadata: namespace: "team-a"}]
		storage: {keyInputs: ["cluster", "namespace", "appNamespace"], key: =~"team-a"}
	}
}

// By default the read is on the hub, in the Application's own namespace, wherever the component
// is placed: settings kept with the project apply on every cluster.
"reads the hub by default, even for a component placed on a spoke": test.#SourceExec & {
	definition: "configmap-local"
	context: {cluster: "spoke-1", namespace: "service-x", appNamespace: "tenant-a"}
	parameter: name: "settings"
	resources: [_settings & {metadata: namespace: "tenant-a"}]
	expect: calls: "vela/kube": "#Get": [{$params: {cluster: "local", resource: metadata: namespace: "tenant-a"}}]
}

// from: placement reads the cluster being rendered for. On a spoke that is the namespace the
// Application's topology placed the component in, which the project is permitted to deploy to.
"from placement reads the placement namespace on a spoke": test.#SourceExec & {
	definition: "configmap-local"
	context: {cluster: "spoke-1", namespace: "service-x", appNamespace: "tenant-a"}
	parameter: {name: "settings", from: "placement"}
	resources: [_settings & {metadata: namespace: "service-x"}]
	expect: calls: "vela/kube": "#Get": [{$params: {cluster: "spoke-1", resource: metadata: namespace: "service-x"}}]
}

// On the hub, from: placement still reads the Application's namespace: a placement namespace on
// the hub would reach other projects' ConfigMaps.
"from placement on the hub reads the Application's namespace": test.#SourceExec & {
	definition: "configmap-local"
	context: {cluster: "local", namespace: "kube-system", appNamespace: "team-a"}
	parameter: {name: "settings", from: "placement"}
	resources: [_settings & {metadata: namespace: "team-a"}]
	expect: calls: "vela/kube": "#Get": [{$params: {cluster: "local", resource: metadata: namespace: "team-a"}}]
}

"from takes only hub or placement": test.#SourceExec & {
	definition: "configmap-local"
	parameter: {name: "settings", from: "elsewhere"}
	expect: error: =~"from"
}
