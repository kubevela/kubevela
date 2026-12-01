// Apply one component to a given cluster and namespace from a custom step, then read what it rendered.
import "vela/oam"

apply: oam.#ApplyComponent & {
	$params: {
		cluster:   "prod-eu"
		namespace: "shop"
		value: {
			name: "frontend"
			type: "webservice"
			properties: {
				image: "nginx:1.25.0"
				port:  80
			}
		}
	}
}

if apply.$returns.output != _|_ {
	readyReplicas: apply.$returns.output.status.readyReplicas
}
