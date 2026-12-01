// Call the function through vela/op, which declares it under the right name.
import "vela/op"

placements: op.#GetPlacementsFromTopologyPolicies & {
	policies: ["topology-hub"]
}
