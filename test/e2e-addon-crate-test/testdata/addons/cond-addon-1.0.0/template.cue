package main

output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	spec: {
		components: []
		workflow: steps: [{
			name: "apply-everything"
			type: "deploy"
			properties: policies: []
		}, {
			name: "own-step"
			type: "cond-note"
		}]
	}
}
