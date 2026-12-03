// Renders a ConfigMap recording the module version it came from, so an
// Application using two lines shows which module each one installed.
kitweb: {
	type:        "component"
	description: "A ConfigMap from mod-defs 2.0.0."
	attributes: workload: definition: {apiVersion: "v1", kind: "ConfigMap"}
}

template: {
	output: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: name: context.name
		data: {
			module:  "2.0.0"
			message: parameter.message
		}
	}
	parameter: message: *"hello" | string
}
