// A source reading a ConfigMap in the Application's own namespace. Installed
// as flow-kit-v1-flow-config, its cache key re-keyed for that name.
import "vela/kube"

"flow-config": {
	type:        "source"
	description: "Reads a ConfigMap's data from the Application's own namespace."
}
template: {
	schema: data: [string]: string

	storage: storageTTL: "30s"

	parameter: {
		// +usage=Name of the ConfigMap, read from the Application's own namespace
		name: string
	}

	_cm: kube.#Get & {
		$params: {
			cluster: context.cluster
			resource: {
				apiVersion: "v1"
				kind:       "ConfigMap"
				metadata: {
					name:      parameter.name
					namespace: context.namespace
				}
			}
		}
	}

	output: data: _cm.$returns.data
}
