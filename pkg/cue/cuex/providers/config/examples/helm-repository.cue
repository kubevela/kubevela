// Check that a Helm chart repository answers with the given credentials, from a ConfigTemplate's validation field,
// so a Config for an unreachable repository is refused when it is created.
import "vela/config"

parameter: {
	url:       string
	username?: string
	password?: string
}

validation: config.#HelmRepository & {
	$params: {
		url: parameter.url
		if parameter.username != _|_ {
			username: parameter.username
		}
		if parameter.password != _|_ {
			password: parameter.password
		}
	}
}
