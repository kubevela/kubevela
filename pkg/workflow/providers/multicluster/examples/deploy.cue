// Deploy the Application's components to the placements its policies choose, what the built-in deploy step does.
// Inline policies apply to this step only, without declaring them on the Application.
import "vela/multicluster"

deploy: multicluster.#Deploy & {
	$params: {
		policies: ["eu-clusters"]
		parallelism:              5
		ignoreTerraformComponent: true
		inlinePolicies: [{
			type: "override"
			properties: components: [{
				name: "frontend"
				properties: replicas: 3
			}]
		}]
	}
}
