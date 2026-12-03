"kit-extra": {
	type: "trait"
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: "kit-extra": "true"
	parameter: {}
}
