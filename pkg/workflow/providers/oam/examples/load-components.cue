// Load the Application's components by name and apply one of them, keeping the properties the Application gave it.
import "vela/oam"

components: oam.#LoadComponets & {}

if components.$returns.value != _|_ {
	apply: oam.#ApplyComponent & {
		$params: {
			value:     components.$returns.value["frontend"]
			cluster:   "prod-eu"
			namespace: "shop"
		}
	}
}
