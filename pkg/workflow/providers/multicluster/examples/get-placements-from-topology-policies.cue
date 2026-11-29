// Resolve the Application's topology policies into the clusters and namespaces they select, so a step can apply
// to each placement itself rather than through deploy.
import "vela/multicluster"

placements: multicluster.#GetPlacementsFromTopologyPolicies & {
	$params: policies: ["eu-clusters", "us-clusters"]
}

if placements.$returns != _|_ {
	targets: [for p in placements.$returns.placements {"\(p.cluster)/\(p.namespace)"}]
}
