// Wait until a Terraform component reports healthy, its cloud resource provisioned.
import (
	"vela/builtin"
	"vela/terraform"
)

database: terraform.#GetConnectionStatus & {
	$params: inputs: componentName: "orders-db"
}

wait: builtin.#ConditionalWait & {
	if database.$returns.outputs.healthy != _|_ {
		$params: continue: database.$returns.outputs.healthy
	}
}
