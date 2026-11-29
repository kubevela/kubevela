// List what an Application has applied, as the ResourceTracker records it, without reading each object back.
import "vela/query"

applied: query.#ListAppliedResources & {
	$params: app: {
		name:      "shop"
		namespace: "default"
		filter: cluster: "prod-eu"
	}
}

if applied.$returns.list != _|_ {
	status: resources: [for r in applied.$returns.list {"\(r.kind)/\(r.name)"}]
}
