"drop-keep": {
	type: "trait"
	annotations: {}
	labels: {}
	description: "Shipped by every version of drop-suite."
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: "drop-keep": "on"
	parameter: {}
}
