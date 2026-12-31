// Publish the endpoint and the Secret reference of a Config the platform keeps, from a SourceDefinition's template.
import "vela/config"

registry: config.#Get & {
	$params: {
		name:      "image-registry-prod"
		namespace: "vela-system"
	}
}

if registry.$returns != _|_ if registry.$returns.phase == "Available" {
	output: {
		registry: registry.$returns.properties.registry
		secret:   registry.$returns.output
	}
}
