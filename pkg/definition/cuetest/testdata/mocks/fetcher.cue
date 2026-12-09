import "vela/kube"

fetcher: {
	type: "component"
	attributes: workload: definition: {
		apiVersion: "v1"
		kind:       "ConfigMap"
	}
}
template: {
	resp: kube.#List & {$params: {resource: {apiVersion: "v1", kind: "ConfigMap"}, filter: namespace: parameter.namespace}}
	output: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		data: {count: "\(len(resp.$returns.items))", first: resp.$returns.items[0].metadata.name}
	}
	parameter: namespace: string
}
