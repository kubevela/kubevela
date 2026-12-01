// Collect the Services an Application's components created, including ones made by a workload, not applied directly.
import "vela/query"

svcs: query.#CollectServices & {
	$params: app: {
		name:      "shop"
		namespace: "default"
		filter: components: ["frontend"]
	}
}

if svcs.$returns.list != _|_ {
	status: services: [for s in svcs.$returns.list if s.object != _|_ {
		name: s.object.metadata.name
		type: s.object.spec.type
	}]
}
