import "vela/test"

// Rendering a chart fetches it, so helm.#Render is mocked.
_chart: {
	definition: "helmchart"
	context: {name: "redis", appName: "shop", namespace: *"team-a" | string}
	_source: *"redis" | string
	parameter: chart: {source: _source, repoURL: "https://charts.example.com", version: "18.1.0"}
	_resources: *[
		{apiVersion: "apps/v1", kind: "StatefulSet", metadata: name: "redis"},
		{apiVersion: "v1", kind: "Service", metadata: name: "redis"},
	] | [...]
	mocks: "vela/helm": "#Render": $returns: resources: _resources
}

"records the release, and renders the chart's resources as outputs": test.#ComponentRender & _chart & {
	expect: {
		output: {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: {
				name:      "redis-helm-release"
				namespace: "team-a"
				labels: {"app.oam.dev/name": "shop", "app.oam.dev/component": "redis", "helm.oam.dev/chart": "redis"}
				annotations: "helm.oam.dev/chart": "redis"
			}
			data: {
				chartSource:      "redis"
				releaseName:      "redis"
				releaseNamespace: "team-a"
				repoURL:          "https://charts.example.com"
				chartVersion:     "18.1.0"
				resourceCount:    "2"
			}
		}
		outputs: {
			"helm-resource-0": {kind: "StatefulSet", metadata: name: "redis"}
			"helm-resource-1": {kind: "Service", metadata: name: "redis"}
		} @exact()
	}
}

"the release defaults to the component, the cache to the Application and component": test.#ComponentRender & _chart & {
	expect: calls: "vela/helm": "#Render": [{$params: {
		chart: {source: "redis", version: "18.1.0"}
		release: {name: "redis", namespace: "team-a"}
		options: cache: key: "shop-redis"
		context: {appName: "shop", appNamespace: "team-a", name: "redis", namespace: "team-a"}
	}}]
}

"the release goes to the cluster the component is rendered for": test.#ComponentRender & _chart & {
	context: cluster: "eu-west"
	expect: calls: "vela/helm": "#Render": [{$params: context: cluster: "eu-west"}]
}

"a render for the hub names the local cluster": test.#ComponentRender & _chart & {
	expect: calls: "vela/helm": "#Render": [{$params: context: cluster: "local"}]
}

"a topology namespace takes the release, and the Application keeps ownership": test.#ComponentRender & _chart & {
	context: {namespace: "team-a-prod", appNamespace: "team-a"}
	expect: calls: "vela/helm": "#Render": [{$params: {
		release: {name: "redis", namespace: "team-a-prod"}
		context: {appNamespace: "team-a", namespace: "team-a-prod"}
	}}]
}

"a named release keeps the Application's namespace": test.#ComponentRender & _chart & {
	parameter: release: name: "cache"
	expect: {
		output: metadata: name: "cache-helm-release"
		calls: "vela/helm": "#Render": [{$params: release: {name: "cache", namespace: "team-a"}}]
	}
}

"a release namespace alone keeps the component's name": test.#ComponentRender & _chart & {
	parameter: release: namespace: "cache-ns"
	expect: {
		output: metadata: name: "redis-helm-release"
		calls: "vela/helm": "#Render": [{$params: release: {name: "redis", namespace: "cache-ns"}}]
	}
}

"values and a cache key pass through": test.#ComponentRender & _chart & {
	parameter: {
		values: replicas: 3
		options: cache: key: "redis-pinned"
	}
	expect: calls: "vela/helm": "#Render": [{$params: {values: replicas: 3, options: cache: key: "redis-pinned"}}]
}

"a chart source that is not a plain name is not a label": test.#ComponentRender & _chart & {
	_source: "oci://registry.example.com/charts/redis"
	expect: output: metadata: {
		labels: "helm.oam.dev/chart"?:     _|_
		annotations: "helm.oam.dev/chart": "oci://registry.example.com/charts/redis"
	}
}

"a chart with nothing to install has no outputs": test.#ComponentRender & _chart & {
	_resources: []
	expect: {
		output: data: resourceCount: "0"
		outputs: {} @exact()
	}
}

"with no health criteria it is deployed": test.#ComponentStatus & _chart & {
	expect: {healthy: true, message: "Deployed"}
}

"healthy when every criterion's condition holds": test.#ComponentStatus & _chart & {
	parameter: healthStatus: [{resource: {kind: "StatefulSet", name: "redis"}, condition: type: "Ready"}]
	observed: outputs: "helm-resource-0": status: conditions: [{type: "Ready", status: "True"}]
	expect: {healthy: true, message: "Deployed"}
}

"not healthy while a condition does not hold": test.#ComponentStatus & _chart & {
	parameter: healthStatus: [{resource: {kind: "StatefulSet", name: "redis"}, condition: type: "Ready"}]
	observed: outputs: "helm-resource-0": status: conditions: [{type: "Ready", status: "False"}]
	expect: {healthy: false, message: "Deploying"}
}

"healthy when a criterion's expected False status holds": test.#ComponentStatus & _chart & {
	parameter: healthStatus: [{resource: {kind: "StatefulSet", name: "redis"}, condition: {type: "Progressing", status: "False"}}]
	observed: outputs: "helm-resource-0": status: conditions: [{type: "Progressing", status: "False"}]
	expect: {healthy: true, message: "Deployed"}
}

"not healthy while a condition expected False is True": test.#ComponentStatus & _chart & {
	parameter: healthStatus: [{resource: {kind: "StatefulSet", name: "redis"}, condition: {type: "Progressing", status: "False"}}]
	observed: outputs: "helm-resource-0": status: conditions: [{type: "Progressing", status: "True"}]
	expect: {healthy: false, message: "Deploying"}
}

"not healthy when no rendered resource matches a criterion": test.#ComponentStatus & _chart & {
	parameter: healthStatus: [{resource: {kind: "Deployment", name: "redis"}, condition: type: "Available"}]
	expect: healthy: false
}

"a criterion without a name matches any resource of its kind": test.#ComponentStatus & _chart & {
	parameter: healthStatus: [{resource: kind: "StatefulSet", condition: type: "Ready"}]
	observed: outputs: "helm-resource-0": status: conditions: [{type: "Ready", status: "True"}]
	expect: healthy: true
}

"a criterion without a name is not met by another kind": test.#ComponentStatus & _chart & {
	parameter: healthStatus: [{resource: kind: "Deployment", condition: type: "Available"}]
	observed: outputs: "helm-resource-0": status: conditions: [{type: "Ready", status: "True"}]
	expect: healthy: false
}

"every rendering option passes through, the cache key still defaulted": test.#ComponentRender & _chart & {
	parameter: options: {
		includeCRDs:     false
		skipTests:       false
		skipHooks:       true
		createNamespace: false
		timeout:         "10m"
		maxHistory:      3
		atomic:          true
		wait:            true
		force:           true
		recreatePods:    true
		cleanupOnFail:   true
	}
	expect: calls: "vela/helm": "#Render": [{$params: options: {
		includeCRDs:     false
		skipTests:       false
		skipHooks:       true
		createNamespace: false
		timeout:         "10m"
		maxHistory:      3
		atomic:          true
		wait:            true
		force:           true
		recreatePods:    true
		cleanupOnFail:   true
		cache: key: "shop-redis"
	}}]
}

// The provider runs the kustomize post-render, so the definition only passes it through.
"a kustomize post-render passes through to the provider": test.#ComponentRender & _chart & {
	parameter: options: postRender: kustomize: {
		patches: [{target: {kind: "StatefulSet", name: "redis"}, patch: "- op: add\n  path: /metadata/labels/team\n  value: platform\n"}]
		patchesStrategicMerge: [{apiVersion: "v1", kind: "Service", metadata: {name: "redis", labels: team: "platform"}}]
		patchesJson6902: [{target: {version: "v1", kind: "Service", name: "redis"}, patch: "- op: add\n  path: /metadata/labels/tier\n  value: cache\n"}]
		images: [{name: "redis", newTag: "7.2"}]
		replicas: [{name: "redis", count: 3}]
	}
	expect: calls: "vela/helm": "#Render": [{$params: options: postRender: kustomize: {
		patches: [{target: {kind: "StatefulSet", name: "redis"}, patch: "- op: add\n  path: /metadata/labels/team\n  value: platform\n"}]
		patchesStrategicMerge: [{apiVersion: "v1", kind: "Service", metadata: {name: "redis", labels: team: "platform"}}]
		patchesJson6902: [{target: {version: "v1", kind: "Service", name: "redis"}, patch: "- op: add\n  path: /metadata/labels/tier\n  value: cache\n"}]
		images: [{name: "redis", newTag: "7.2"}]
		replicas: [{name: "redis", count: 3}]
	}}]
}

// Credentials and values sources are read from the Application's namespace, wherever the release
// is installed.
"chart credentials, a release namespace and values sources pass through": test.#ComponentRender & _chart & {
	parameter: {
		chart: auth: secretRef: {name: "charts-login", namespace: "team-a"}
		release: {name: "cache", namespace: "cache"}
		valuesFrom: [
			{kind: "ConfigMap", name: "redis-defaults"},
			{kind: "Secret", name: "redis-auth", namespace: "team-a", key: "values.yaml", optional: true},
		]
	}
	expect: {
		output: metadata: {name: "cache-helm-release", namespace: "cache"}
		calls: "vela/helm": "#Render": [{$params: {
			chart: auth: secretRef: {name: "charts-login", namespace: "team-a"}
			release: {name: "cache", namespace: "cache"}
			valuesFrom: [
				{kind: "ConfigMap", name: "redis-defaults", optional?: _|_},
				{kind: "Secret", name: "redis-auth", namespace: "team-a", key: "values.yaml", optional: true},
			]
		}}]
	}
}

// Post-rendering is handed to the provider as configuration, not applied here:
// the renderer runs inside vela/helm, after Helm has produced the manifests.
// What this definition owes is passing the template through unchanged.
"a post-render CUE template passes through to the provider": test.#ComponentRender & _chart & {
	parameter: options: postRender: cue: template: """
		patch: {
			if context.resource.kind == "StatefulSet" {
				spec: template: spec: {
					// +patchKey=name
					containers: [{name: "redis", env: [{name: "DEPLOY_ENV", value: "prod"}]}]
				}
			}
		}
		"""
	expect: calls: "vela/helm": "#Render": [{$params: options: postRender: cue: template: """
		patch: {
			if context.resource.kind == "StatefulSet" {
				spec: template: spec: {
					// +patchKey=name
					containers: [{name: "redis", env: [{name: "DEPLOY_ENV", value: "prod"}]}]
				}
			}
		}
		"""}]
}

// Absent is absent: a chart with no postRender must not grow an empty block in
// the provider call, since that is what tells the provider nothing is configured.
"no post-render configuration reaches the provider when none is set": test.#ComponentRender & _chart & {
	expect: calls: "vela/helm": "#Render": [{$params: options: postRender?: _|_}]
}
