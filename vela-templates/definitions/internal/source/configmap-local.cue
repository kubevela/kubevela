import "vela/kube"

"configmap-local": {
	type: "source"
	annotations: {}
	labels: {}
	description: "Reads a ConfigMap's data from the Application's own namespace on the hub, or, with from: placement, from the cluster being rendered for. Values are strings, as Kubernetes stores them."
}

template: {
	schema: {
		data: [string]: string
	}

	storage: {
		storageTTL:     "5m"
		onStaleFailure: "use-stale"
	}

	parameter: {
		// +usage=Name of the ConfigMap
		name: string
		// +usage=Where to read it. hub (the default) reads the Application's own namespace on the hub, wherever the component is placed. placement reads the cluster the component is rendered for: on the hub, the Application's own namespace; on another cluster, the namespace the Application's topology placed the component in.
		from: *"hub" | "placement"
	}

	// On a managed cluster, the placement namespace is one the Application's topology deploys
	// to, which the project is permitted to use. On the hub, a placement namespace could be
	// another project's: the read runs as the controller, so it stays in the Application's own.
	_onSpoke: parameter.from == "placement" && context.cluster != "local" && context.cluster != ""
	_cluster: [if _onSpoke {context.cluster}, "local"][0]
	_namespace: [if _onSpoke {context.namespace}, context.appNamespace][0]

	_cm: kube.#Get & {
		$params: {
			cluster: _cluster
			resource: {
				apiVersion: "v1"
				kind:       "ConfigMap"
				metadata: {
					name:      parameter.name
					namespace: _namespace
				}
			}
		}
	}

	output: data: _cm.$returns.data
}
