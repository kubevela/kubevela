// Load the Application's components as a list, in the order the Application declares them, to apply them one by one.
import "vela/oam"

components: oam.#LoadComponetsInOrder & {}

if components.$returns.value != _|_ {
	names: [for c in components.$returns.value {c.name}]
}
