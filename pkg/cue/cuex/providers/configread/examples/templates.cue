// List the ConfigTemplates any namespace may use.
import "vela/config"

shared: config.#Templates & {
	$params: {}
}

if shared.$returns != _|_ {
	output: names: [for t in shared.$returns.templates if t.scope == "system" {t.name}]
}
