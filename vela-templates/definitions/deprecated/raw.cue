raw: {
	type: "component"
	annotations: {}
	labels: {
		"definition.oam.dev/deprecated":              "true"
		"definition.oam.dev/permit-deprecated-usage": "true"
	}
	description: "Raw allow users to specify raw K8s object in properties. This definition is DEPRECATED, please use 'k8s-objects' instead."
	attributes: workload: type: "autodetects.core.oam.dev"
}
template: {
	output: parameter
	parameter: {}
}
