"cond-thing": {
	type: "component"
	annotations: {}
	labels: {}
	description: "A component type naming the CondThing CRD that cond-addon installs."
	attributes: workload: definition: {
		apiVersion: "cond.example.com/v1"
		kind:       "CondThing"
	}
}
template: {
	output: {
		apiVersion: "cond.example.com/v1"
		kind:       "CondThing"
		metadata: name: context.name
		spec: note: parameter.note
	}
	parameter: note: *"hello" | string
}
