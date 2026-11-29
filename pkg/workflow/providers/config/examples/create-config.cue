// Store registry credentials as a config built from the image-registry template, so other steps and applications can use them.
import "vela/config"

create: config.#CreateConfig & {
	$params: {
		name:      "my-registry"
		namespace: "vela-system"
		template:  "image-registry"
		config: {
			registry: "registry.example.com"
			auth: {
				username: "deployer"
				password: "s3cret"
			}
		}
	}
}
