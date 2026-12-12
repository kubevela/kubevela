import "vela/test"

_web: {
	definition: "service-account"
	context: {name: "web", namespace: "shop"}
	workload: {
		apiVersion: "apps/v1"
		kind:       "Deployment"
		metadata: name: "web"
		spec: template: spec: {
			serviceAccountName: "default"
			containers: [{name: "web", image: "shop:1.0"}]
		}
	}
}

"runs the pods as an existing ServiceAccount": test.#TraitRender & _web & {
	parameter: name: "shop-reader"
	expect: {
		output: spec: template: spec: {
			serviceAccountName: "shop-reader"
			containers: [{name: "web", image: "shop:1.0"}]
		}
		outputs: {} @exact()
	}
}

"a name is required": test.#TraitRender & _web & {
	parameter: create: true
	expect: error: template: [=~"serviceAccountName: incomplete value"]
}

"create makes the ServiceAccount too": test.#TraitRender & _web & {
	parameter: {name: "shop-reader", create: true}
	expect: {
		outputs: {
			"service-account": {apiVersion: "v1", kind: "ServiceAccount", metadata: name: "shop-reader"}
		} @exact()
	}
}

"namespace privileges become a Role bound to the account": test.#TraitRender & _web & {
	parameter: {
		name: "shop-reader"
		privileges: [{verbs: ["get", "list"], apiGroups: [""], resources: ["configmaps"], resourceNames: ["shop-config"]}]
	}
	expect: {
		outputs: {
			role: {
				apiVersion: "rbac.authorization.k8s.io/v1"
				kind:       "Role"
				metadata: name: "shop-reader"
				rules: [{verbs: ["get", "list"], apiGroups: [""], resources: ["configmaps"], resourceNames: ["shop-config"], nonResourceURLs?: _|_}]
			}
			"role-binding": {
				apiVersion: "rbac.authorization.k8s.io/v1"
				kind:       "RoleBinding"
				metadata: name: "shop-reader"
				roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "shop-reader"}
				subjects: [{kind: "ServiceAccount", name: "shop-reader"}]
			}
		} @exact()
	}
}

"cluster privileges become a ClusterRole named for the namespace": test.#TraitRender & _web & {
	parameter: {
		name: "shop-reader"
		privileges: [{scope: "cluster", verbs: ["get"], nonResourceURLs: ["/healthz"]}]
	}
	expect: {
		outputs: {
			"cluster-role": {
				kind: "ClusterRole"
				metadata: name: "shop:shop-reader"
				rules: [{verbs: ["get"], nonResourceURLs: ["/healthz"], apiGroups?: _|_, resources?: _|_}]
			}
			"cluster-role-binding": {
				kind: "ClusterRoleBinding"
				metadata: name: "shop:shop-reader"
				roleRef: {kind: "ClusterRole", name: "shop:shop-reader"}
				subjects: [{kind: "ServiceAccount", name: "shop-reader", namespace: "shop"}]
			}
		} @exact()
	}
}

"privileges of both scopes are split between the two kinds of role": test.#TraitRender & _web & {
	parameter: {
		name: "shop-reader"
		privileges: [
			{verbs: ["get"], resources: ["pods"]},
			{scope: "cluster", verbs: ["list"], resources: ["nodes"]},
		]
	}
	expect: {
		outputs: {
			role: rules: [{verbs: ["get"], resources: ["pods"]}]
			"role-binding": _
			"cluster-role": rules: [{verbs: ["list"], resources: ["nodes"]}]
			"cluster-role-binding": _
		} @exact()
	}
}

"an unknown scope is rejected": test.#TraitRender & _web & {
	parameter: {name: "shop-reader", privileges: [{scope: "global", verbs: ["get"]}]}
	expect: error: {
		parameter: [=~"scope"] @contains()
	}
}

"a Role outside vela-system may not grant escalate, bind or impersonate": test.#TraitRender & _web & {
	parameter: {
		name: "shop-admin"
		privileges: [{verbs: ["get", "bind"], apiGroups: ["rbac.authorization.k8s.io"], resources: ["clusterroles"]}]
	}
	expect: error: user: [=~"the bind verb may not be granted to a ServiceAccount in namespace shop"]
}

"a Role outside vela-system may not grant escalate": test.#TraitRender & _web & {
	parameter: {
		name: "shop-admin"
		privileges: [{verbs: ["escalate"], apiGroups: ["rbac.authorization.k8s.io"], resources: ["roles"]}]
	}
	expect: error: user: [=~"the escalate verb may not be granted to a ServiceAccount in namespace shop"]
}

"a Role outside vela-system may not grant impersonate": test.#TraitRender & _web & {
	parameter: {
		name: "shop-admin"
		privileges: [{verbs: ["impersonate"], apiGroups: [""], resources: ["serviceaccounts"]}]
	}
	expect: error: user: [=~"the impersonate verb may not be granted to a ServiceAccount in namespace shop"]
}

"a Role outside vela-system may not grant every verb on roles": test.#TraitRender & _web & {
	parameter: {
		name: "shop-admin"
		privileges: [{verbs: ["*"], apiGroups: ["rbac.authorization.k8s.io"], resources: ["roles"]}]
	}
	expect: error: user: [=~"the [*] verb may not be granted on roles to a ServiceAccount in namespace shop"]
}

"a Role outside vela-system may grant every verb on other resources": test.#TraitRender & _web & {
	parameter: {
		name: "shop-editor"
		privileges: [{verbs: ["*"], apiGroups: [""], resources: ["configmaps"]}]
	}
	expect: outputs: role: rules: [{verbs: ["*"], apiGroups: [""], resources: ["configmaps"], resourceNames?: _|_, nonResourceURLs?: _|_}]
}

"a Role in vela-system may grant them": test.#TraitRender & {
	definition: "service-account"
	context: {name: "web", namespace: "vela-system"}
	workload: _web.workload
	parameter: {
		name: "operator"
		privileges: [{verbs: ["escalate", "bind", "impersonate"], apiGroups: ["rbac.authorization.k8s.io"], resources: ["roles"]}]
	}
	expect: outputs: role: rules: [{verbs: ["escalate", "bind", "impersonate"], apiGroups: ["rbac.authorization.k8s.io"], resources: ["roles"], resourceNames?: _|_, nonResourceURLs?: _|_}]
}
