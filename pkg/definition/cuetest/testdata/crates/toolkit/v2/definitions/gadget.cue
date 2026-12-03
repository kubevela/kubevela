gadget: {
	type:        "trait"
	description: "Labels a workload as a gadget, with its tier"
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: {
		gadget: "v2"
		tier:   parameter.tier
	}
	parameter: tier: *"standard" | string
}
