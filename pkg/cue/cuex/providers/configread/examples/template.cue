// Read which properties a ConfigTemplate requires.
import "vela/config"

template: config.#Template & {
	$params: name: "image-registry"
}

if template.$returns != _|_ if template.$returns.schema != _|_ {
	// A template with nothing required has no such list.
	output: required: [if template.$returns.schema.required != _|_ {template.$returns.schema.required}, []][0]
}
