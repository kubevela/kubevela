"swap-old": {
	type: "trait"
	annotations: {}
	labels: {}
	description: "Shipped by swap-suite 1.0.0 only."
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: swap: "old"
	parameter: {}
}
