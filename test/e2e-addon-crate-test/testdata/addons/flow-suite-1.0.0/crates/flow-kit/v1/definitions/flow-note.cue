// A workflow step applying a ConfigMap whose data comes from its parameter.
import "vela/kube"

"flow-note": {
	type:        "workflow-step"
	description: "Applies a ConfigMap in the Application's namespace holding the given data."
}
template: {
	apply: kube.#Apply & {$params: value: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: {
			name:      parameter.name
			namespace: context.namespace
		}
		data: parameter.data
	}}
	parameter: {
		// +usage=Name of the ConfigMap to apply
		name: string
		// +usage=Data the ConfigMap holds
		data: [string]: string
	}
}
