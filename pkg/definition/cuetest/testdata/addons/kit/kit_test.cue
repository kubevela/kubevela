import "vela/test"

"by default, the extra trait and the gadget line are left out": test.#AddonRender & {
	addon: "."
	expect: {
		plan: {
			scenarios: {extras: false, gadgets: false, "no-gateway": false}
			definitions: "kit-extra": false
			crates: "kit-inline": lines: v2: false
		}
		definitions: TraitDefinition: "kit-base": metadata: name: "kit-base"
		application: metadata: annotations: "addons.oam.dev/plan": =~"\"extras\":false"
	}
}

"the extras scenario installs the extra trait": test.#AddonRender & {
	addon: "."
	parameter: extras: true
	apis: gateway: true
	expect: {
		plan: scenarios: {extras: true, "no-gateway": false}
		definitions: TraitDefinition: "kit-extra": metadata: name: "kit-extra"
	}
}

"an API the case leaves out is not served": test.#AddonRender & {
	addon: "."
	parameter: extras: true
	expect: plan: {apis: gateway: false, scenarios: "no-gateway": true}
}

"crates install as components, after the addon's resources": test.#AddonRender & {
	addon: "."
	parameter: gadgets: true
	expect: components: {
		"crate-widget-kit": {type: "crate", properties: version: "1.0.0", dependsOn: ["kit-resources"]}
		"crate-kit-inline": {type: "k8s-objects", dependsOn: ["kit-resources"]}
	}
}

"facts: an older vela-core is refused": test.#AddonRender & {
	addon: "."
	facts: {vela: "v1.11.2", featureGates: EnableCrateComponent: true}
	expect: error: =~"KubeVela >=1.12.0; vela-core is v1.11.2"
}

"facts: a gate that is off is refused": test.#AddonRender & {
	addon: "."
	facts: {vela: "v1.12.0", featureGates: EnableCrateComponent: false, apis: ["Gadget.example.com"]}
	expect: error: =~"feature gate EnableCrateComponent is off"
}

"facts: a scenario's requirement applies only when it holds": test.#AddonRender & {
	addon: "."
	parameter: gadgets: true
	facts: {vela: "v1.12.0", kubernetes: "v1.30.2", featureGates: EnableCrateComponent: true, apis: ["Gadget.example.com"]}
	expect: error: =~"Kubernetes >=1.31.0; the cluster is v1.30.2"
}

"facts: a scenario's feature gate is checked when it holds": test.#AddonRender & {
	addon: "."
	parameter: extras: true
	apis: gateway: true
	facts: {vela: "v1.12.0", featureGates: {EnableCrateComponent: true, EnableGlobalPolicies: false}, apis: ["Gadget.example.com"]}
	expect: error: =~"feature gate EnableGlobalPolicies is off in vela-core \\(system.conditional\\[1\\]\\)"
}

"facts: a scenario's feature gate on": test.#AddonRender & {
	addon: "."
	parameter: extras: true
	apis: gateway: true
	facts: {vela: "v1.12.0", featureGates: {EnableCrateComponent: true, EnableGlobalPolicies: true}, apis: ["Gadget.example.com"]}
	expect: plan: scenarios: extras: true
}

"facts: an inline crate's requirements are checked": test.#AddonRender & {
	addon: "."
	facts: {vela: "v1.12.0", kubernetes: "v1.31.0", featureGates: EnableCrateComponent: true}
	expect: error: =~"needs the API Gadget.example.com"
}

"facts: all met": test.#AddonRender & {
	addon: "."
	parameter: gadgets: true
	facts: {vela: "v1.12.0", kubernetes: "v1.31.0", featureGates: EnableCrateComponent: true, apis: ["Gadget.example.com"]}
	expect: plan: crates: "kit-inline": lines: v2: true
}
