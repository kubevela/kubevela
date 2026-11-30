package main

output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	metadata: annotations: {
		if context.cluster.kubernetesVersion != _|_ {
			if context.cluster.kubernetesVersion.minor >= 31 {
				"kit.oam.dev/gateway-api": "v1"
			}
		}
		if context.cluster.velaVersion != _|_ {
			"kit.oam.dev/vela": context.cluster.velaVersion.semver
		}
		if context.addon.previousScenarios != _|_ {
			if context.addon.previousScenarios.gadgets {
				"kit.oam.dev/had-gadgets": "true"
			}
		}
		if context.addon.previousParameters != _|_ {
			if context.addon.previousParameters.extras != _|_ {
				"kit.oam.dev/previous-extras": "\(context.addon.previousParameters.extras)"
			}
		}
		if context.system.featureGates != _|_ {
			if context.system.featureGates.EnableGlobalPolicies != _|_ {
				if context.system.featureGates.EnableGlobalPolicies {
					"kit.oam.dev/global-policies": "on"
				}
			}
		}
	}
	spec: {
		components: []
		// A migration runs only on an upgrade from 0.x; the outer guard keeps
		// a fresh install, which has no previousVersion, from reading .major.
		if context.addon.previousVersion != _|_ {
			if context.addon.previousVersion.major < 1 {
				workflow: steps: [{
					name: "migrate-from-0"
					type: "apply-object"
					properties: value: {
						apiVersion: "v1"
						kind:       "ConfigMap"
						metadata: {name: "kit-migrated", namespace: context.addon.namespace}
						data: from: context.addon.previousVersion.semver
					}
				}]
			}
		}
	}
}
