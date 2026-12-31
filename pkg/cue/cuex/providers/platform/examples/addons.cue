// Name the enabled addons, from a SourceDefinition's template installed in vela-system.
import "vela/platform"

enabled: platform.#Addons & {
	$params: {}
}

if enabled.$returns != _|_ {
	output: addons: [for a in enabled.$returns.addons {a.name}]
}
