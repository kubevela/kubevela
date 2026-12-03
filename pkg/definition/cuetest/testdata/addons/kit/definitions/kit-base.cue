"kit-base": {
	type: "trait"
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: "kit-base": "true"
	parameter: {}
}
