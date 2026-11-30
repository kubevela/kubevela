gadget: {
	type:        "trait"
	description: "Labels a workload as a gadget"
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: gadget: "v1"
	parameter: {}
}
