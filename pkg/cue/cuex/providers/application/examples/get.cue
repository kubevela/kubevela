// Read where another Application's component is deployed, from a SourceDefinition's template.
import "vela/application"

shop: application.#Get & {
	$params: name: "shop"
}

if shop.$returns != _|_ {
	output: {
		healthy: shop.$returns.healthy
		clusters: [for s in shop.$returns.services if s.name == "web" {s.cluster}]
	}
}
