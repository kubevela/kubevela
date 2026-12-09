import "vela/test"

"one mock answers every call": test.#ComponentRender & {
	definition: "reader"
	parameter: secret: "creds"
	mocks: "vela/kube": "#Get": $returns: {apiVersion: "v1", kind: "Secret", data: password: "hunter2"}
	expect: output: data: password: "hunter2"
}

"$params choose the mock": test.#ComponentRender & {
	definition: "reader"
	parameter: secret: "creds"
	mocks: "vela/kube": "#Get": [
		{$params: resource: metadata: name: "other", $returns: data: password: "wrong"},
		{$params: resource: metadata: {name: "creds", namespace: "default"}, $returns: data: password: "right"},
		{$returns: data: password: "fallback"},
	]
	expect: output: data: password: "right"
}

"an unmocked call fails": test.#ComponentRender & {
	definition: "reader"
	parameter: secret: "creds"
	expect: error: =~"unmocked call vela/kube.#Get with \\$params"
}

"a list": test.#ComponentRender & {
	definition: "fetcher"
	parameter: namespace: "team-a"
	mocks: "vela/kube": "#List": {
		$params: filter: namespace: "team-a"
		$returns: items: [{metadata: name: "first"}, {metadata: name: "second"}]
	}
	expect: output: data: {count: "2", first: "first"}
}

"a mock must fit the real signature": test.#ComponentRender & {
	definition: "fetcher"
	parameter: namespace: "team-a"
	mocks: "vela/kube": "#List": $returns: "not an object"
	expect: error: =~"the mock.s \\$returns does not fit its signature"
}
