// Hold a step until a Config has been rendered, then use one of its properties.
import (
	"vela/builtin"
	"vela/config"
)

db: config.#Get & {
	$params: name: "db"
}

wait: builtin.#ConditionalWait & {
	if db.$returns != _|_ {
		$params: {
			continue: db.$returns.phase == "Available"
			message:  "waiting for config db"
		}
	}
}

host: *"" | string
if db.$returns != _|_ if db.$returns.phase == "Available" {
	host: db.$returns.properties.host
}
