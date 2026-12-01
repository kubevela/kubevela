// Read a Config made with `vela config create` from a SourceDefinition's template, passing on its properties and
// references (never the contents) to the objects its ConfigTemplate rendered.
import "vela/velaconfig"

config: velaconfig.#Read & {
	$params: {
		name:      "image-registry-prod"
		namespace: "vela-system"
	}
}

if config.$returns != _|_ {
	output: {
		registry: config.$returns.properties.registry
		secret:   velaconfig.#ObjectRef & config.$returns.output
	}
}
