// Read whether a cluster is joined, from a SourceDefinition's template installed in vela-system.
import "vela/cluster"

edge: cluster.#Get & {
	$params: name: "edge-1"
}

if edge.$returns != _|_ {
	output: joined: edge.$returns.found
}
