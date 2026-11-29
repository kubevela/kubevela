// Wait until a Terraform component's cloud resource is provisioned and its connection Secret written.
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
