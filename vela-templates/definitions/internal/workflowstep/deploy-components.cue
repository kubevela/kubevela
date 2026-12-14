import (
	"strings"
	"vela/builtin"
	"vela/multicluster"
	"vela/oam"
)

"deploy-components": {
	type: "workflow-step"
	annotations: {
		"category": "Application Delivery"
	}
	labels: {
		"scope": "Application"
	}
	description: "Deploy each component to the cluster(s) resolved from its own topology policies. Applies are executed sequentially, one at a time -- unlike \"deploy\", there is no parallelism setting to configure."
}
template: {
	components: oam.#LoadComponets

	// Each loaded component with its requests in order (a name may be requested more
	// than once), keyed by name, so a name is looked up rather than compared with
	// every other. The loaded components come first, so they deploy in their own order.
	// Until the components load, $returns.value is absent (an optional field): every
	// read of it is guarded, so the step neither fails nor deploys before then.
	_byName: {
		if components.$returns.value != _|_ for name, comp in components.$returns.value {(name): loaded: comp}
		for i, entry in parameter.components {(entry.name): requests: "\(i)": entry}
	}

	// Only once the components have loaded: before then a lookup would find every
	// name missing, and fail the step.
	_missingComponents: [if components.$returns.value != _|_ for entry in parameter.components if _byName[entry.name].loaded == _|_ {entry.name}]

	if len(_missingComponents) > 0 {
		validateComponents: builtin.#Fail & {
			$params: message: "component(s) not found in application: \(strings.Join(_missingComponents, ", "))"
		}
	}

	// Gated so nothing is applied unless every component name is valid.
	if len(_missingComponents) == 0 {
		deploy: {
			// The component is read as x.loaded: a loop variable named "value" would be
			// shadowed by the $params.value field below. One comprehension, not one
			// nested in another, which the evaluator handles far faster at scale.
			for name, x in _byName if x.loaded != _|_ && x.requests != _|_ for _, entry in x.requests {
				"\(name)": {
					placements: multicluster.#GetPlacementsFromTopologyPolicies & {
						$params: policies: entry.policies
					}
					apply: {
						for p in placements.$returns.placements {
							"\(p.cluster)-\(p.namespace)": oam.#ApplyComponent & {
								$params: {
									value:     x.loaded
									cluster:   p.cluster
									namespace: p.namespace
								}
							}
						}
					}
				}
			}
		}
	}

	parameter: {
		// +usage=Per-component mapping of which topology policies determine its target cluster(s)
		components: [...{
			// +usage=the name of the component in the application to apply
			name: string
			// +usage=names of topology policies (declared at the Application level) used to resolve this component's target cluster(s)
			policies: [...string]
		}]
	}
}
