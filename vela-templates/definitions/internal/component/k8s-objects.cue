"k8s-objects": {
	type: "component"
	annotations: {}
	labels: {}
	description: "K8s-objects allow users to specify raw K8s objects in properties"
	attributes: {
		workload: type: "autodetects.core.oam.dev"
		// Healthy once applied, unless the kstatus parameter switches kstatus on.
		status: healthPolicy: #"""
			isHealth: true
			if parameter.kstatus != _|_ {
				kstatus: parameter.kstatus
			}
			"""#
	}
}
template: {
	output: {
		if len(parameter.objects) > 0 {
			parameter.objects[0]
		}
		...
	}

	outputs: {
		for i, v in parameter.objects {
			if i > 0 {
				"objects-\(i)": v
			}
		}
	}
	parameter: {
		objects: [...{}]
		// +usage=Judge the objects' health with kstatus, the readiness rules kubectl and Flux use. Without it the component is healthy once its objects are applied
		kstatus?: close({
			// +usage=Switch kstatus health on. Off by default here; a crate's auxiliary tiers have it on unless their kstatus block sets enabled: false.
			enabled: *false | bool
			// +usage=For kinds kstatus has no rules for, wait for Ready=True, Established=True or an observed generation that has caught up. kstatus otherwise calls such an object healthy before its controller has reported anything
			strict: *false | bool
			// +usage=Objects not checked. An entry matches an object when every field it sets matches: the output name (output, objects-1, ...), group, kind or name
			exclude?: [...{
				output?: string
				group?:  string
				kind?:   string
				name?:   string
			}]
		})
	}
}
