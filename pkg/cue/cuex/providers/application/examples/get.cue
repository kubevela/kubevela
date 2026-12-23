// Hold a workflow step until another Application is healthy, such as the database an app is delivered after.
import (
	"vela/application"
	"vela/builtin"
)

parameter: {
	// +usage=The Application to wait for
	name: string
}

db: application.#Get & {
	$params: name: parameter.name
}

wait: builtin.#ConditionalWait & {
	if db.$returns != _|_ {
		$params: {
			continue: db.$returns.healthy && !db.$returns.stale
			message:  "waiting for \(parameter.name) to be healthy"
		}
	}
}
