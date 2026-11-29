// Render an addon from a registry into the Application that installs it, as the output of a component template.
// This is how the built-in addon component type installs an addon declared in an Application.
import "vela/addon"

parameter: {
	addon:   *"fluxcd" | string
	version: *"" | string
	properties: {...}
}

render: addon.#Render & {
	$params: {
		addon:      parameter.addon
		version:    parameter.version
		registry:   "KubeVela"
		properties: parameter.properties
		namespace:  "default"
		placement: clusters: ["local", "prod-eu"]
	}
}

if render.$returns != _|_ {
	output: render.$returns.application
}
