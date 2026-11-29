// Render a crate's definitions from a crate registry into an Application, as the output of a component template,
// which is how the built-in crate component type installs one.
import "vela/crate"

parameter: {
	crate:   *"postgres" | string
	version: *"" | string
}

render: crate.#Render & {
	$params: {
		crate:     parameter.crate
		version:   parameter.version
		namespace: "default"
	}
}

if render.$returns != _|_ {
	output: render.$returns.application
}
