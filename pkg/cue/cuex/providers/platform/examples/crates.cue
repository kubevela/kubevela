// Map each installed crate to its version, from a SourceDefinition's template installed in vela-system.
import "vela/platform"

installed: platform.#Crates & {
	$params: {}
}

if installed.$returns != _|_ {
	output: versions: {for c in installed.$returns.crates {(c.name): c.version}}
}
