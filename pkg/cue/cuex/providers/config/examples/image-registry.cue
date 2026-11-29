// Check that an image registry accepts the credentials a Config is created with, from a ConfigTemplate's
// validation field, so a wrong password is refused when the Config is written rather than when an image is pulled.
import "vela/config"

parameter: {
	registry: string
	auth?: {
		username: string
		password: string
	}
}

validation: config.#ImageRegistry & {
	$params: {
		registry: parameter.registry
		if parameter.auth != _|_ {
			auth: parameter.auth
		}
	}
}
