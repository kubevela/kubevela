// Read whether an addon is enabled and healthy, from a SourceDefinition's template installed in vela-system.
import "vela/platform"

certManager: platform.#Addon & {
	$params: name: "cert-manager"
}

if certManager.$returns != _|_ {
	output: ready: certManager.$returns.found && certManager.$returns.healthy
}
