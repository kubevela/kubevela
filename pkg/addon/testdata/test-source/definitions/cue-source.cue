import "vela/kube"

"test-cue-source": {
	type: "source"
	annotations: {}
	labels: {}
	description: "Reads a ConfigMap's data from the Application's own namespace."
}

template: {
	schema: {
		data: [string]: string
	}

	parameter: {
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
