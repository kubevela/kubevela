// Read which properties a ConfigTemplate requires.
import "vela/config"

template: config.#Template & {
	$params: name: "image-registry"
}

if template.$returns != _|_ if template.$returns.schema != _|_ {
	output: required: template.$returns.schema.required
}
