// List the objects an Application's components created, with their live status, to report on them from a view.
import "vela/query"

resources: query.#ListResourcesInApp & {
	$params: app: {
		name:       "shop"
		namespace:  "default"
		withStatus: true
		filter: {
			components: ["frontend"]
			kind:       "Deployment"
			apiVersion: "apps/v1"
		}
	}
}

if resources.$returns.list != _|_ {
	status: deployments: [for r in resources.$returns.list if r.object != _|_ {
		cluster: r.cluster
		name:    r.object.metadata.name
	}]
}
