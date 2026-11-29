// List every config made from the image-registry template in a namespace, and collect their names.
import "vela/config"

list: config.#ListConfig & {
	$params: {
		template:  "image-registry"
		namespace: "vela-system"
	}
}

names: [...string]
if list.$returns != _|_ {
	names: [for c in list.$returns.configs {c.name}]
}
