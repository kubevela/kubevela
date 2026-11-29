// Read an Application's applied resources with the tree of objects each one owns, as VelaUX's resource view shows it.
import "vela/query"

tree: query.#GetApplicationTree & {
	app: {
		name:      "shop"
		namespace: "default"
		filter: queryNewest: true
	}
}

if tree.list != _|_ {
	status: resources: tree.list
}
