// Name the clusters of a region, from a SourceDefinition's template installed in vela-system.
import "vela/cluster"

europe: cluster.#List & {
	$params: labels: region: "eu"
}

if europe.$returns != _|_ {
	output: clusters: [for c in europe.$returns.clusters {c.name}]
}
