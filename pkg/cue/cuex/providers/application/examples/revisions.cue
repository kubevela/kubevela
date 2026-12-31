// Find the last revision of an Application whose workflow succeeded, as the one to go back to.
import "vela/application"

history: application.#Revisions & {
	$params: name: "checkout"
}

if history.$returns != _|_ {
	_good: [for r in history.$returns.revisions if r.succeeded {r.name}]
	if len(_good) > 0 {
		output: lastGood: _good[len(_good)-1]
	}
}
