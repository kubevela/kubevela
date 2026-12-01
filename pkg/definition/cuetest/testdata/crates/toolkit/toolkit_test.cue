import "vela/test"

"both lines install by default, stamped": test.#CrateRender & {
	crate: "."
	expect: {
		lines: {v1: true, v2: true}
		definitions: {
			TraitDefinition: {
				"toolkit-v1-gadget": {
					metadata: {
						namespace: "vela-system"
						labels: {
							"definition.oam.dev/crate":             "toolkit"
							"definition.oam.dev/crate-api-version": "v1"
							"definition.oam.dev/name":              "gadget"
						}
						annotations: "definition.oam.dev/crate-full-name": "toolkit-v1-gadget"
					}
					spec: {crate: "toolkit", apiVersion: "v1"}
				}
				"toolkit-v2-gadget": spec: {crate: "toolkit", apiVersion: "v2"}
			}
			WorkflowStepDefinition: "toolkit-v2-announce": spec: apiVersion: "v2"
		}
		application: metadata: name: "crate-toolkit"
	}
}

"a source is keyed by its installed name": test.#CrateRender & {
	crate: "."
	expect: definitions: SourceDefinition: "toolkit-v2-catalog": {
		metadata: annotations: "definition.oam.dev/cache-key-rules": =~"."
		spec: schematic: cue: template: =~#"key: "toolkit-v2-catalog-"#
	}
}

"the settings go to the runtime clusters": test.#CrateRender & {
	crate: "."
	expect: objects: {
		runtime: ConfigMap: "toolkit-settings": {
			line: "v2"
			object: data: tier: "standard"
		}
		hub?: _|_
	}
}

"a parameter leaves line v1 out": test.#CrateRender & {
	crate: "."
	parameter: legacy: false
	expect: {
		lines: {v1: false, v2: true}
		definitions: TraitDefinition: "toolkit-v1-gadget"?: _|_
	}
}

"a parameter of the wrong type is refused": test.#CrateRender & {
	crate: "."
	parameter: legacy: "yes"
	expect: error: =~"crate toolkit parameters"
}

"facts: an older cluster leaves line v2 out, with its objects": test.#CrateRender & {
	crate: "."
	facts: {vela: "v1.12.0", kubernetes: "v1.29.3", featureGates: EnableCrateComponent: true}
	expect: {
		lines: {v1: true, v2: false}
		objects: runtime?: _|_
	}
}

"facts: a cluster below the crate's floor is refused": test.#CrateRender & {
	crate: "."
	facts: {vela: "v1.12.0", kubernetes: "v1.27.1", featureGates: EnableCrateComponent: true}
	expect: error: "crate system requirements not met: crate toolkit needs Kubernetes >=1.28.0; the cluster is v1.27.1"
}

"facts: line v2's feature gate is checked when it installs": test.#CrateRender & {
	crate: "."
	facts: {vela: "v1.12.0", kubernetes: "v1.31.0", featureGates: EnableCrateComponent: false}
	expect: error: =~"line v2 of crate toolkit needs the feature gate EnableCrateComponent, which is off"
}

"facts: a line that does not install is not checked": test.#CrateRender & {
	crate: "."
	parameter: next: false
	facts: {vela: "v1.12.0", kubernetes: "v1.31.0", featureGates: EnableCrateComponent: false}
	expect: lines: {v1: true, v2: false}
}

"the installer can leave a line out": test.#CrateRender & {
	crate: "."
	skipLines: ["v1"]
	expect: lines: {v1: false, v2: true}
}

"the installer can install only the lines it names": test.#CrateRender & {
	crate: "."
	onlyLines: ["v1"]
	expect: lines: {v1: true, v2: false}
}

"a deprecated line stays, marked": test.#CrateRender & {
	crate: "."
	skipLines: ["v1"]
	deprecatedLines: v1: "addon:toolkit-addon@1.0.0"
	expect: {
		lines: v1: true
		definitions: TraitDefinition: "toolkit-v1-gadget": metadata: {
			labels: "definition.oam.dev/deprecated": "true"
			annotations: "definition.oam.dev/deprecated-by": "addon:toolkit-addon@1.0.0"
		}
	}
}

"a deprecated definition stays, marked": test.#CrateRender & {
	crate: "."
	deprecatedDefinitions: "v2/announce": "addon:toolkit-addon@1.1.0"
	expect: definitions: {
		WorkflowStepDefinition: "toolkit-v2-announce": metadata: annotations: "definition.oam.dev/deprecated-by": "addon:toolkit-addon@1.1.0"
		TraitDefinition: "toolkit-v2-gadget": metadata: labels: "definition.oam.dev/deprecated"?: _|_
	}
}

"a line the crate does not have is refused": test.#CrateRender & {
	crate: "."
	onlyLines: ["v3"]
	expect: error: =~"crate toolkit has no line v3"
}

_workload: {apiVersion: "apps/v1", kind: "Deployment", metadata: name: "web"}

"Form 3: a trait of line v2": test.#TraitRender & {
	definition: "toolkit/v2/gadget"
	workload:   _workload
	parameter: tier: "gold"
	expect: output: metadata: labels: {gadget: "v2", tier: "gold"}
}

"Form 3: the trait of the same name in line v1": test.#TraitRender & {
	definition: "toolkit/v1/gadget"
	workload:   _workload
	expect: output: metadata: labels: gadget: "v1"
}

"Form 3: a trait attached to a component": test.#ComponentRender & {
	definition: "../../traits/app"
	parameter: image: "nginx"
	traits: [{definition: "toolkit/v2/gadget"}]
	expect: output: metadata: labels: {gadget: "v2", tier: "standard"}
}

"a file path still names a definition": test.#TraitRender & {
	definition: "v1/definitions/gadget"
	workload:   _workload
	expect: output: metadata: labels: gadget: "v1"
}

"Form 3: a workflow step": test.#WorkflowStepExec & {
	definition: "toolkit/v2/announce"
	parameter: message: "hello"
	expect: {
		phase: "succeeded"
		resources: [{apiVersion: "v1", kind: "ConfigMap", metadata: name: "announcement", data: message: "hello"}]
	}
}

"Form 3: a source": test.#SourceExec & {
	definition: "toolkit/v2/catalog"
	context: appName: "shop"
	expect: {
		output: app: "shop"
		// The cache key is the installed name's, as the controller keys it.
		storage: key: =~"^toolkit-v2-catalog-"
	}
}
