// Read an Application's applied resources with the tree of objects each one owns, as VelaUX's resource view shows it.
import "vela/query"

tree: query.#GetApplicationTree & {
	$params: app: {
		name:      "shop"
		namespace: "default"
		filter: queryNewest: true
	}
}

if tree.$returns.list != _|_ {
	status: resources: tree.$returns.list
}
