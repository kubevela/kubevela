// Collect the names of the image registries configured in the Application's namespace.
import "vela/config"

registries: config.#List & {
	$params: template: "image-registry"
}

names: [...string]
if registries.$returns != _|_ {
	names: [for c in registries.$returns.configs {c.name}]
}
