// Load the Application's Terraform components, to provision cloud resources before deploying what needs them.
import "vela/terraform"

cloud: terraform.#LoadTerraformComponents & {}

if cloud.$returns != _|_ {
	names: [for c in cloud.$returns.outputs.components {c.name}]
}
