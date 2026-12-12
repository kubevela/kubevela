import "vela/test"

_sync: {
	definition: "sync"
	parameter: {config: "settings", peers: "team-b"}
	mocks: "vela/kube": {
		"#Get": $returns: {apiVersion: "v1", kind: "ConfigMap", data: message: "hello"}
		"#List": $returns: items: [{}, {}]
	}
}

"exactly these calls": test.#ComponentRender & _sync & {
	expect: calls: "vela/kube": {
		"#Get": [{$params: resource: {kind: "ConfigMap", metadata: name: "settings"}}]
		"#List": [{$params: filter: namespace: "team-b"}]
	}
}

"what a mock returned is recorded": test.#ComponentRender & _sync & {
	expect: calls: "vela/kube": "#Get": [{$returns: data: message: "hello"}]
}

"in any order": test.#ComponentRender & _sync & {
	expect: calls: "vela/kube": "#List": [{$params: resource: kind: "ConfigMap"}] @contains()
}

"a call that was not made": test.#ComponentRender & _sync & {
	expect: calls: "vela/kube": "#List": [{$params: resource: kind: "Secret"}] @contains() @not()
}

"fails on purpose": test.#ComponentRender & _sync & {
	expect: calls: "vela/kube": "#List": [{$params: filter: namespace: "team-c"}]
}
