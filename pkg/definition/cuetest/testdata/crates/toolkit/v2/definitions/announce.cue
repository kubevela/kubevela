import "vela/kube"

announce: {
	type:        "workflow-step"
	description: "Writes an announcement ConfigMap"
}
template: {
	apply: kube.#Apply & {
		$params: value: {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: {name: "announcement", namespace: context.namespace}
			data: message: parameter.message
		}
	}
	parameter: message: string
}
