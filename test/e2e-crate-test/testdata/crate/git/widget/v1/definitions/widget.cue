// The git suite tags this tree as several crates and versions, writing each
// one's _crate.cue as it does.
widget: {
	type:        "component"
	description: "A ConfigMap, from a crate read out of a git registry."
	attributes: workload: definition: {apiVersion: "v1", kind: "ConfigMap"}
}

template: {
	output: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: name: context.name
		data: message:  parameter.message
	}
	parameter: message: *"hello from git" | string
}
