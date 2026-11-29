// Render a component to its Kubernetes objects without applying them, to inspect or hand them to another step.
import "vela/oam"

render: oam.#RenderComponent & {
	$params: {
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

if render.$returns.output != _|_ {
	workload: render.$returns.output
}
