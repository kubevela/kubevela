// List the clusters this hub manages, to fan a step out over every one of them.
import "vela/multicluster"

clusters: multicluster.#ListClusters & {}

if clusters.$returns != _|_ {
	// One entry per cluster, named as `vela cluster list` shows them.
	targets: [for c in clusters.$returns.outputs.clusters {cluster: c}]
}
