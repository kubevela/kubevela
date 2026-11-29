// Read a config's properties and use one of them later in the step.
import "vela/config"

read: config.#ReadConfig & {
	$params: {
		name:      "my-registry"
		namespace: "vela-system"
	}
}

registry: *"" | string
if read.$returns != _|_ {
	registry: read.$returns.config.registry
}
