// List the image registries configured in the Application's namespace.
import "vela/config"

registries: config.#List & {
	$params: template: "image-registry"
}

if registries.$returns != _|_ {
	output: names: [for c in registries.$returns.configs {c.name}]
}
