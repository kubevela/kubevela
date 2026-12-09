import "vela/kube"

sync: {
	type: "component"
	attributes: workload: definition: {
		apiVersion: "v1"
		kind:       "ConfigMap"
	}
}
template: {
	settings: kube.#Get & {
		$params: resource: {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: {name: parameter.config, namespace: context.namespace}
		}
	}
	listed: kube.#List & {
		$params: {
			resource: {apiVersion: "v1", kind: "ConfigMap"}
			filter: namespace: parameter.peers
		}
	}
	output: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		data: {
			message: settings.$returns.data.message
			peers:   "\(len(listed.$returns.items))"
		}
	}
	parameter: {
		config: string
		peers:  string
	}
}
