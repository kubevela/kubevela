// Read the Kubernetes events recorded for one pod, to show why it isn't starting. Events are matched on the object's
// uid, so the pod is read first.
import (
	"vela/kube"
	"vela/query"
)

// "" is the hub cluster; name a member cluster to look there instead.
pod: kube.#Read & {
	$params: cluster: ""
	$params: value: {
		apiVersion: "v1"
		kind:       "Pod"
		metadata: {
			name:      "frontend-7d9c6b5f4-x2lqk"
			namespace: "shop"
		}
	}
}

if pod.$returns.value.metadata.uid != _|_ {
	podEvents: query.#SearchEvents & {
		$params: {
			cluster: pod.$params.cluster
			value:   pod.$returns.value
		}
	}
	if podEvents.$returns.list != _|_ {
		status: events: [for e in podEvents.$returns.list {"\(e.reason): \(e.message)"}]
	}
}
