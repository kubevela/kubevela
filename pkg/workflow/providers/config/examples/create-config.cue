// Store registry settings as a config built from the image-registry template, in the Application's own namespace,
// where its other steps can read them.
import "vela/config"

create: config.#CreateConfig & {
	$params: {
		name:      "my-registry"
		namespace: context.namespace
		template:  "image-registry"
		config: {
			registry: "registry.example.com"
			auth: {
				username: "deployer"
				password: "<password>"
			}
		}
	}
}
