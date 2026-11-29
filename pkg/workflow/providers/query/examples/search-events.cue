// Read the Kubernetes events recorded for one object in a cluster, to show why a pod is not starting.
import "vela/query"

podEvents: query.#SearchEvents & {
	$params: {
		cluster: "prod-eu"
		value: {
			apiVersion: "v1"
			kind:       "Pod"
			metadata: {
				name:      "frontend-7d9c6b5f4-x2lqk"
				namespace: "shop"
			}
		}
	}
}

if podEvents.$returns.list != _|_ {
	status: events: [for e in podEvents.$returns.list {"\(e.reason): \(e.message)"}]
}
