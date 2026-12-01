"gated": {
	type: "component"
	annotations: {}
	labels: {}
	description: "A trivial component that renders a single ConfigMap, installed only once its auxiliary tier is ready."
	attributes: {
		workload: {
			definition: {
				apiVersion: "v1"
				kind:       "ConfigMap"
			}
		}
	}
}
template: {
	output: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: {
			name: context.name
		}
		data: {
			widget: parameter.message
		}
	}
	parameter: {
		// message is the value stored in the ConfigMap.
		message: *"hello from the readiness gate" | string
	}
}
