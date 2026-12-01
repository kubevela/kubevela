"drop-gone": {
	type: "trait"
	annotations: {}
	labels: {}
	description: "Shipped by drop-suite 1.0.0 only."
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: "drop-gone": "on"
	parameter: {}
}
