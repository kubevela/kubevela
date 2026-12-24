// Name the components a team may choose between, from a SourceDefinition's template installed in vela-system.
import "vela/platform"

databases: platform.#Definitions & {
	$params: {
		type: "component"
		labels: "definition.oam.dev/provides": "postgres"
	}
}

if databases.$returns != _|_ {
	output: choices: [for d in databases.$returns.definitions if !d.deprecated {d.name}]
}
