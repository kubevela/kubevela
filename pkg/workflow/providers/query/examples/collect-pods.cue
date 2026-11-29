// Collect the pods behind an Application's components, following each workload down to its pods, for a pod view.
import "vela/query"

pods: query.#CollectPods & {
	$params: app: {
		name:      "shop"
		namespace: "default"
		filter: components: ["frontend"]
	}
}

if pods.$returns.list != _|_ {
	status: podList: [for p in pods.$returns.list if p.object != _|_ {
		cluster: p.cluster
		name:    p.object.metadata.name
		phase:   p.object.status.phase
	}]
}
