// Remove a config that is no longer needed.
import "vela/config"

remove: config.#DeleteConfig & {
	$params: {
		name:      "my-registry"
		namespace: "vela-system"
	}
}
