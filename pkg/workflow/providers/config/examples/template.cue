// Fail a step early when the ConfigTemplate it needs is not installed.
import (
	"vela/builtin"
	"vela/config"
)

template: config.#Template & {
	$params: name: "image-registry"
}

if template.$returns != _|_ if !template.$returns.found {
	fail: builtin.#Fail & {
		$params: message: "config template image-registry is not installed"
	}
}
