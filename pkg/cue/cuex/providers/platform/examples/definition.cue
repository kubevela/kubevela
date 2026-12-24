// Read which parameters a definition requires, from a SourceDefinition's template installed in vela-system.
import "vela/platform"

webservice: platform.#Definition & {
	$params: {
		type: "component"
		name: "webservice"
	}
}

if webservice.$returns != _|_ {
	output: required: webservice.$returns.required
}
