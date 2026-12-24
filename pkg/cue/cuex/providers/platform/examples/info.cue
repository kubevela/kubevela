// Read whether a feature gate is on, from a SourceDefinition's template installed in vela-system.
import "vela/platform"

gates: platform.#Info & {
	$params: {}
}

if gates.$returns != _|_ {
	output: celExpressions: gates.$returns.featureGates.EnableCelExpressions
}
