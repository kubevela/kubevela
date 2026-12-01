scenarios: {
	extras: {label: "With the extra trait", when: parameter.extras, example: parameter: extras: true}
	gadgets: {label: "With gadgets", when: parameter.gadgets, example: parameter: gadgets: true}
	"own-gateway": {
		label:   "with a Gateway the addon installs"
		hidden:  true
		when:    parameter.extras && parameter.gateway == "install"
		example: parameter: {extras: true, gateway: "install"}
	}
}
system: {
	conditional: [
		{kubernetes: ">=1.31.0", scenario: "gadgets"},
		{featureGates: ["EnableGlobalPolicies"], scenario: "extras"},
	]
}
definitions: [{name: "kit-extra", scenario: "extras"}]
crates: {
	"kit-inline": {
		lines: [{apiVersion: "v2", scenario: "gadgets"}]
		parameters: tier: parameter.tier
	}
	"widget-kit": {
		lines: [{apiVersion: "v2", scenario: "gadgets"}]
		parameters: tier: parameter.tier
	}
}
upgrades: {
	deny: [{from: "<0.5.0", to: ">=1.0.0", reason: "upgrade to 0.9 first"}]
	breaking: [{name: "kit-1", from: "<1.0.0", to: ">=1.0.0", message: "1.0 renames the gadget parameters"}]
}
