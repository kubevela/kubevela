// Name the unhealthy Applications of a team, from a SourceDefinition's template. The namespace has to be the
// Application's own, or one that lets it read.
import "vela/application"

team: application.#List & {
	$params: labels: team: "payments"
}

if team.$returns != _|_ {
	output: unhealthy: [for a in team.$returns.applications if !a.healthy {a.name}]
}
