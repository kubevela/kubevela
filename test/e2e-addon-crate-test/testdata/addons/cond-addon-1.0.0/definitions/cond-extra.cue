"cond-extra": {
	type: "trait"
	annotations: {}
	labels: {}
	description: "Installed by cond-addon only with parameter extras."
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: "cond-extra": "on"
	parameter: {}
}
