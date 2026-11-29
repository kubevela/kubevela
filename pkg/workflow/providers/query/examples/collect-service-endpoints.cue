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
	urls: [for ep in endpoints.$returns.list if ep.endpoint.host != _|_ if ep.endpoint.host != "" {
		// The application protocol (http, https) where the endpoint has one, else the transport's.
		let scheme = [if ep.endpoint.appProtocol != _|_ if ep.endpoint.appProtocol != "" {ep.endpoint.appProtocol}, "tcp"][0]
		let path = [if ep.endpoint.path != _|_ if ep.endpoint.path != "/" {ep.endpoint.path}, ""][0]
		"\(scheme)://\(ep.endpoint.host):\(ep.endpoint.port)\(path)"
	}]
}
