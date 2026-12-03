"cond-base": {
	type: "trait"
	annotations: {}
	labels: {}
	description: "Always installed by cond-addon."
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: "cond-base": "on"
	parameter: {}
}
