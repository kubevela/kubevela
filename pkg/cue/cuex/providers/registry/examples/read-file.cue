// Read an optional file from an addon registry the cluster already has configured, from a SourceDefinition's
// template, falling back to a default when the registry does not have it.
import (
	"encoding/yaml"
	"vela/registry"
)

file: registry.#ReadFile & {
	$params: {
		registry: "KubeVela"
		path:     "overrides/values.yaml"
		ref:      "main"
	}
}

if file.$returns != _|_ {
	output: [
		if file.$returns.found {yaml.Unmarshal(file.$returns.content)},
		{replicas: 1},
	][0]
}
