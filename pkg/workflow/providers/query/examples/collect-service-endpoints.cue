// Collect the endpoints an Application exposes (Services, Ingresses, gateways), to print a URL for each.
import "vela/query"

endpoints: query.#CollectServiceEndpoints & {
	$params: app: {
		name:      "shop"
		namespace: "default"
		filter: components: ["frontend"]
	}
}

if endpoints.$returns.list != _|_ {
	urls: [for ep in endpoints.$returns.list if ep.endpoint.host != _|_ {
		"\(ep.endpoint.protocol)://\(ep.endpoint.host):\(ep.endpoint.port)"
	}]
}
