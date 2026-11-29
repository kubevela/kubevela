// Find where an application's topology policies place it.
import "vela/multicluster"

placements: multicluster.#GetPlacementsFromTopologyPolicies & {
	$params: policies: ["topology-hub"]
}
