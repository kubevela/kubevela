// Collect the names of the ConfigTemplates any namespace may use.
import "vela/config"

shared: config.#Templates & {
	$params: {}
}

names: [...string]
if shared.$returns != _|_ {
	names: [for t in shared.$returns.templates if t.scope == "system" {t.name}]
}
