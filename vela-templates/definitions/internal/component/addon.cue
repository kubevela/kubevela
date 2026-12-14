import (
	"vela/addon"
)

"addon": {
	// What this renders is fetched from a registry and can change while the
	// properties stay the same (a new tag, or a tag re-pushed), so every workflow
	// run applies it again rather than only when the properties change.
	annotations: {
		"definition.oam.dev/redispatch-on-workflow-run": "true"
		// The addon's own Application always lives in vela-system, whichever
		// namespace installs the addon; this lets Applications outside it do so.
		"definition.oam.dev/allowed-system-namespace-types": "Application.v1beta1.core.oam.dev"
	}
	attributes: {
		workload: type: "autodetects.core.oam.dev"
		// The rendered output is the addon's own Application, so this component is
		// only as healthy as that Application is. Without this, an addon whose
		// Application is failing reports healthy, because a component with no
		// healthPolicy is healthy by default.
		status: {
			healthPolicy: #"""
				_app: {
					phase:    *"" | string
					services: *[] | [...{...}]
					if context.output.status != _|_ {
						if context.output.status.status != _|_ {
							phase: context.output.status.status
						}
						if context.output.status.services != _|_ {
							services: context.output.status.services
						}
					}
				}
				_unhealthy: [ for s in _app.services if !s.healthy {s}]
				isHealth: _app.phase == "running" && len(_unhealthy) == 0
				"""#
			customStatus: #"""
				_app: {
					phase:    *"" | string
					services: *[] | [...{...}]
					if context.output.status != _|_ {
						if context.output.status.status != _|_ {
							phase: context.output.status.status
						}
						if context.output.status.services != _|_ {
							services: context.output.status.services
						}
					}
				}
				_unhealthy: [ for s in _app.services if !s.healthy {s}]
				// Ready:<healthy>/<total> of the owned Application's components, the same
				// shape webservice reports, naming the first failing one so there is
				// somewhere to look. Its own message stays on its own Application.
				_ready: len(_app.services) - len(_unhealthy)
				_first: name: *"" | string
				_reason: *"" | string
				if len(_unhealthy) > 0 {
					_first:  _unhealthy[0]
					_reason: " \(_first.name) unhealthy"
				}
				if len(_unhealthy) == 0 {
					if _app.phase != "running" {
						if _app.phase != "" {
							_reason: " \(_app.phase)"
						}
					}
				}
				if len(_app.services) > 0 {
					message: "Ready:\(_ready)/\(len(_app.services))\(_reason)"
				}
				// Nothing to count yet, so the phase is all there is to report.
				if len(_app.services) == 0 {
					if _app.phase == "" {
						message: "pending"
					}
					if _app.phase != "" {
						message: _app.phase
					}
				}
				"""#
		}
	}
	description: "Install an addon as a component; the addon's Application is tracked by this Application."
	labels: {}
	type: "component"
}

template: {
	_render: addon.#Render & {
		$params: {
			addon:               parameter.addon
			version:             parameter.version
			registry:            parameter.registry
			properties:          parameter.properties
			skipVersionValidate: parameter.skipVersionValidation
			// The owned addon Application lives in vela-system, so this is the
			// only record of where its crates install their definitions.
			namespace: context.namespace
			if parameter.placement != _|_ {
				placement: parameter.placement
			}
			if parameter.acknowledge != _|_ {
				acknowledge: parameter.acknowledge
			}
		}
	}

	output: _render.$returns.application

	parameter: {
		// +usage=Addon name. Defaults to the component name.
		addon: *context.name | string
		// +usage=Exact addon version. Empty selects the latest stable version.
		version: *"" | string
		// +usage=Name of an addon registry added with `vela addon registry add`. Empty searches the configured registries.
		registry: *"" | string
		// +usage=The parameters of the addon itself, passed to its templates.
		// An open struct (defaults to empty) so any addon-specific parameters
		// are accepted; kept as a plain struct (not a "*{} | {...}" union) so
		// the SDK generator produces valid code.
		properties: {...}
		// +usage=If true, skip the check of the KubeVela and Kubernetes versions that the addon requires.
		// +ui:advanced
		skipVersionValidation: *false | bool
		// +usage=Clusters that the addon installs on. Its inline crates, and its imported crates that set no placement of their own, follow it and keep their hub objects on the hub. Refused for an addon that defines its own topology policy or workflow.
		placement?: {
			// +usage=Names of the clusters, as `vela cluster list` shows them. `local` is the hub. Do not set it together with `clusterLabelSelector`.
			clusters?: [...string]
			// +usage=Cluster labels to match. All labels must match. Do not set it together with `clusters`.
			clusterLabelSelector?: [string]: string
			// +usage=If true, the install succeeds when `clusterLabelSelector` matches no cluster.
			allowEmpty?: bool
		}
		// +usage=Breaking upgrade boundaries, named in the addon's upgrade rules, that this upgrade may cross.
		// +ui:advanced
		acknowledge?: [...string]
	}
}
