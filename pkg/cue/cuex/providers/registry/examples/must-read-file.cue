// Read a file that has to be in the registry, failing the render with its path when it is not, rather than
// carrying on with empty content.
import "vela/registry"

file: registry.#MustReadFile & {
	$params: {
		registry: "KubeVela"
		path:     "policies/default.json"
	}
}

if file.$returns != _|_ {
	output: content: file.$returns.content
}
