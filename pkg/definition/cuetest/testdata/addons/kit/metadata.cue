scenarios: {
	extras: {label: "With the extra trait", when: parameter.extras, example: parameter: extras: true}
	gadgets: {label: "With gadgets", when: parameter.gadgets, example: parameter: gadgets: true}
	"no-gateway": {
		label:   "if the cluster has no Gateway API"
		hidden:  true
		when:    parameter.extras && !system.apis.gateway
		example: {parameter: extras: true, apis: gateway: false}
	}
}
system: {
	apis: gateway: {group: "gateway.networking.k8s.io", kind: "Gateway"}
	conditional: [
		{kubernetes: ">=1.31.0", scenario: "gadgets"},
		{featureGates: ["EnableGlobalPolicies"], scenario: "extras"},
	]
}
definitions: [{name: "kit-extra", scenario: "extras"}]
crates: "kit-inline": lines: [{apiVersion: "v2", scenario: "gadgets"}]
