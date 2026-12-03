"swap-new": {
	type: "trait"
	annotations: {}
	labels: {}
	description: "Shipped by swap-suite 1.1.0, replacing swap-old."
	replaces: ["swap-old"]
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: swap: "new"
	parameter: {}
}
