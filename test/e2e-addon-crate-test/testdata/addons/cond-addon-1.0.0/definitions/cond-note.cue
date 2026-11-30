import "vela/kube"

"cond-note": {
	type: "workflow-step"
	annotations: {}
	labels: {}
	description: "A workflow step cond-addon ships and its own workflow runs."
}
template: {
	apply: kube.#Apply & {$params: value: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: {
			name:      "cond-addon-note"
			namespace: "vela-system"
		}
		data: ran: "yes"
	}}
	parameter: {}
}
