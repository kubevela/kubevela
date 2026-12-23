import "vela/kube"

"namespace-owner": {
	type:        "policy"
	description: "Labels the Application with the owner its namespace names."
	annotations: {}
	labels: {}
	attributes: scope: "Application"
}

template: {
	parameter: {}
	_ns: kube.#Get & {$params: resource: {apiVersion: "v1", kind: "Namespace", metadata: name: context.namespace}}
	output: labels: owner: _ns.$returns.metadata.labels.owner
}
