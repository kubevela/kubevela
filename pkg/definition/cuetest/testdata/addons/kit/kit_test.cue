import "vela/test"

"by default, the extra trait and the gadget line are left out": test.#AddonRender & {
	addon: "."
	expect: {
		plan: {
			scenarios: {extras: false, gadgets: false, "own-gateway": false}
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
	expect: {
		plan: scenarios: {extras: true, "own-gateway": false}
		definitions: TraitDefinition: "kit-extra": metadata: name: "kit-extra"
	}
}

"a hidden scenario reads the parameters": test.#AddonRender & {
	addon: "."
	parameter: {extras: true, gateway: "install"}
	expect: plan: scenarios: "own-gateway": true
}

"crates install as components, after the addon's resources": test.#AddonRender & {
	addon: "."
	parameter: gadgets: true
	expect: components: {
		"crate-widget-kit": {type: "crate", properties: version: "1.0.0", dependsOn: ["kit-resources"]}
		"crate-kit-inline": {type: "k8s-objects", dependsOn: ["kit-resources"]}
	}
}

"crate parameters: computed from the addon's, passed to each crate": test.#AddonRender & {
	addon: "."
	parameter: tier: "premium"
	expect: {
		plan: crates: {
			"kit-inline": parameters: tier: "premium"
			"widget-kit": parameters: tier: "premium"
		}
		components: "crate-widget-kit": properties: parameters: tier: "premium"
		application: metadata: annotations: "addons.oam.dev/plan": !~"premium"
	}
}

"facts: an older vela-core is refused": test.#AddonRender & {
	addon: "."
	facts: {vela: "v1.11.2", featureGates: EnableCrateComponent: true}
	expect: error: =~"KubeVela >=1.12.0; vela-core is v1.11.2"
}

"facts: a gate that is off is refused": test.#AddonRender & {
	addon: "."
	facts: {vela: "v1.12.0", featureGates: EnableCrateComponent: false}
	expect: error: =~"needs feature gate EnableCrateComponent, which is off"
}

"facts: a scenario's requirement applies only when it holds": test.#AddonRender & {
	addon: "."
	parameter: gadgets: true
	facts: {vela: "v1.12.0", kubernetes: "v1.30.2", featureGates: EnableCrateComponent: true}
	expect: error: =~"Kubernetes >=1.31.0; the cluster is v1.30.2"
}

"facts: a scenario's feature gate is checked when it holds": test.#AddonRender & {
	addon: "."
	parameter: extras: true
	facts: {vela: "v1.12.0", featureGates: {EnableCrateComponent: true, EnableGlobalPolicies: false}}
	expect: error: =~"needs feature gate EnableGlobalPolicies, which is off in vela-core \\(requirements\\[1\\]\\)"
}

"facts: a scenario's feature gate on": test.#AddonRender & {
	addon: "."
	parameter: extras: true
	facts: {vela: "v1.12.0", featureGates: {EnableCrateComponent: true, EnableGlobalPolicies: true}}
	expect: plan: scenarios: extras: true
}

"facts: an inline crate's requirements are checked": test.#AddonRender & {
	addon: "."
	facts: {vela: "v1.12.0", kubernetes: "v1.28.4", featureGates: EnableCrateComponent: true}
	expect: error: =~"crate kit-inline needs Kubernetes >=1.29.0; the cluster is v1.28.4"
}

"facts: all met": test.#AddonRender & {
	addon: "."
	parameter: gadgets: true
	facts: {vela: "v1.12.0", kubernetes: "v1.31.0", featureGates: EnableCrateComponent: true}
	expect: plan: crates: "kit-inline": lines: v2: true
}

"previousVersion: a fresh install has none, and the nested guard renders": test.#AddonRender & {
	addon: "."
	expect: application: {
		metadata: annotations: "addons.oam.dev/previous-version"?: _|_
		spec: workflow: steps: [...{name: !="migrate-from-0"}]
	}
}

"previousVersion: an upgrade from 0.x runs the migration": test.#AddonRender & {
	addon:           "."
	previousVersion: "0.9.0"
	acknowledge: ["kit-1"]
	expect: application: {
		metadata: annotations: "addons.oam.dev/previous-version": "0.9.0"
		spec: workflow: steps: [{name: "migrate-from-0", properties: value: data: from: "0.9.0"}, ...]
	}
}

"previousVersion: a downgrade from 1.x does not": test.#AddonRender & {
	addon:           "."
	previousVersion: "1.1.0"
	expect: application: {
		metadata: annotations: "addons.oam.dev/previous-version": "1.1.0"
		spec: workflow: steps: [...{name: !="migrate-from-0"}]
	}
}

"upgrade rules: a move the addon denies is refused": test.#AddonRender & {
	addon:           "."
	previousVersion: "0.4.0"
	expect: error: =~"addon kit cannot upgrade from 0.4.0 to 1.0.0: upgrade to 0.9 first"
}

"upgrade rules: a breaking boundary needs acknowledging": test.#AddonRender & {
	addon:           "."
	previousVersion: "0.9.0"
	expect: error: =~"crosses kit-1: 1.0 renames the gadget parameters"
}

"inUse: a line the plan leaves out stays, deprecated, while in use": test.#AddonRender & {
	addon:           "."
	previousVersion: "1.1.0"
	inUse: ["kit-inline/v2/gadget", "widget-kit/v2/widget@v3"]
	expect: {
		plan: crates: {
			"kit-inline": deprecatedLines: v2: "addon:kit@1.0.0"
			"widget-kit": deprecatedLines: v2: "addon:kit@1.0.0"
		}
		components: "crate-widget-kit": properties: {
			skipLines?: _|_
			deprecatedLines: v2: "addon:kit@1.0.0"
		}
	}
}

"inUse: a line nothing uses is left out": test.#AddonRender & {
	addon:           "."
	previousVersion: "1.1.0"
	inUse: ["kit-inline/v1/gadget"]
	expect: {
		plan: crates: "kit-inline": {lines: v2: false, deprecatedLines?: _|_}
		components: "crate-widget-kit": properties: {
			skipLines: ["v2"]
			deprecatedLines?: _|_
		}
	}
}

"namespace: templates see the namespace the addon installs into": test.#AddonRender & {
	addon:           "."
	namespace:       "kubevela"
	previousVersion: "0.9.0"
	acknowledge: ["kit-1"]
	expect: application: {
		metadata: namespace: "kubevela"
		spec: workflow: steps: [{name: "migrate-from-0", properties: value: metadata: namespace: "kubevela"}, ...]
	}
}

"namespace: vela-system by default": test.#AddonRender & {
	addon:           "."
	previousVersion: "0.9.0"
	acknowledge: ["kit-1"]
	expect: application: {
		metadata: namespace: "vela-system"
		spec: workflow: steps: [{name: "migrate-from-0", properties: value: metadata: namespace: "vela-system"}, ...]
	}
}

"facts: templates see the hub's versions and feature gates": test.#AddonRender & {
	addon: "."
	facts: {vela: "v1.12.0", kubernetes: "v1.31.0", featureGates: {EnableCrateComponent: true, EnableGlobalPolicies: true}}
	expect: application: metadata: annotations: {
		"kit.oam.dev/gateway-api":     "v1"
		"kit.oam.dev/vela":            "1.12.0"
		"kit.oam.dev/global-policies": "on"
	}
}

"facts: an older cluster and a gate off": test.#AddonRender & {
	addon: "."
	facts: {vela: "v1.12.0", kubernetes: "v1.30.2", featureGates: {EnableCrateComponent: true, EnableGlobalPolicies: false}}
	expect: application: metadata: annotations: {
		"kit.oam.dev/gateway-api"?:     _|_
		"kit.oam.dev/global-policies"?: _|_
	}
}

"facts: without them, templates see no hub": test.#AddonRender & {
	addon: "."
	expect: application: metadata: annotations: {
		"kit.oam.dev/gateway-api"?:     _|_
		"kit.oam.dev/vela"?:            _|_
		"kit.oam.dev/global-policies"?: _|_
	}
}

"previousParameters: switching gadgets off sees the scenario it came from": test.#AddonRender & {
	addon: "."
	previousParameters: gadgets: true
	expect: application: metadata: annotations: {
		"kit.oam.dev/had-gadgets":      "true"
		"kit.oam.dev/previous-extras"?: _|_
	}
}

"previousParameters: templates see the parameters a change came from": test.#AddonRender & {
	addon: "."
	parameter: extras:          false
	previousParameters: extras: true
	expect: application: metadata: annotations: {
		"kit.oam.dev/previous-extras": "true"
		"kit.oam.dev/had-gadgets"?:    _|_
	}
}

"previousParameters: unchanged parameters are no change": test.#AddonRender & {
	addon: "."
	parameter: extras:          true
	previousParameters: extras: true
	expect: application: metadata: annotations: {
		"kit.oam.dev/previous-extras"?: _|_
		"kit.oam.dev/had-gadgets"?:     _|_
	}
}

"previousParameters: a fresh install has none": test.#AddonRender & {
	addon: "."
	parameter: extras: true
	expect: application: metadata: annotations: "kit.oam.dev/previous-extras"?: _|_
}
