import (
	"vela/test"
	"vela/kube"
)

// A namespace KubeVela manages as an environment carries its name.
envNamespace: kube.#Apply & {$params: value: {
	apiVersion: "v1"
	kind:       "Namespace"
	metadata: {
		name: "shop-prod"
		labels: {"namespace.oam.dev/env": "prod", team: "payments"}
		annotations: owner: "payments"
	}
}} @before()

"a managed namespace is its environment": test.#SourceExec & {
	definition: "vela-env"
	context: {namespace: "shop-prod", appNamespace: "shop-prod"}
	expect: output: {
		name:      "prod"
		namespace: "shop-prod"
		managed:   true
		labels: {"namespace.oam.dev/env": "prod", team: "payments"}
		annotations: owner: "payments"
	}
}

"an unmanaged namespace is named after itself": test.#SourceExec & {
	definition: "vela-env"
	context: {namespace: "plain", appNamespace: "plain"}
	expect: output: {name: "plain", namespace: "plain", managed: false}
}

"caches per namespace": test.#SourceExec & {
	definition: "vela-env"
	context: {namespace: "plain", appNamespace: "plain"}
	expect: storage: {ttl: "5m", onStaleFailure: "use-stale", keyInputs: ["appNamespace"]}
}

// A component placed in another namespace still describes its own Application's environment:
// the read runs as the controller, so the placement namespace would reach the labels and
// annotations of a namespace the Application's users may not read.
"reads the Application's namespace, not where a component is placed": test.#SourceExec & {
	definition: "vela-env"
	context: {namespace: "plain", appNamespace: "shop-prod"}
	expect: output: {name: "prod", namespace: "shop-prod", managed: true}
}
