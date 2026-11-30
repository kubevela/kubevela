import (
	"vela/op"
)

"apply-remaining": {
	type: "workflow-step"
	annotations: {
		"category": "Application Delivery"
	}
	labels: {
		"ui-hidden":                                  "true"
		"definition.oam.dev/deprecated":              "true"
		"definition.oam.dev/permit-deprecated-usage": "true"
		"scope":                                      "Application"
	}
	description: "Apply remaining components and traits"
}
template: {
	// apply remaining components and traits
	apply: op.#ApplyRemaining & {
		parameter
	}

	parameter: {
		// +usage=Declare the name of the component
		exceptions?: [...string]
	}
}
