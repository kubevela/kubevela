kitweb: {
	type:        "component"
	description: "A ConfigMap, from a definition module read out of a git registry."
	attributes: workload: definition: {apiVersion: "v1", kind: "ConfigMap"}
}

template: {
	output: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: name: context.name
		data: message:  parameter.message
	}
	parameter: message: *"hello from git-defs" | string
}
