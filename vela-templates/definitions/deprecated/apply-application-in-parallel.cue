import (
	"vela/op"
)

"apply-application-in-parallel": {
	type: "workflow-step"
	annotations: {}
	labels: {
		"ui-hidden":                                  "true"
		"definition.oam.dev/deprecated":              "true"
		"definition.oam.dev/permit-deprecated-usage": "true"
		"scope":                                      "Application"
	}
	description: "Apply components of an application in parallel for your workflow steps"
}
template: {
	output: op.#ApplyApplicationInParallel & {}
}
