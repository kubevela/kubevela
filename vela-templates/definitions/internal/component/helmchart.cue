// helmchart.cue - Component definition for Helm charts

import (
	"vela/helm"
)

"helmchart": {
	type: "component"
	annotations: {
		"definition.oam.dev/description": "Deploy Helm charts natively in KubeVela without FluxCD"
	}
	labels: {
		"custom.definition.oam.dev/category": "helm"
	}
	attributes: {
		workload: type: "autodetects.core.oam.dev"
		status: {
			healthPolicy: #"""
				_healthCheck: {
					_criteria: [] | *parameter.healthStatus
					if len(_criteria) > 0 {
						_criteriaResults: [ for criterion in _criteria {
							_targetKind: criterion.resource.kind
							// an empty name matches any resource of the kind
							_targetName: [if criterion.resource.name != _|_ {criterion.resource.name}, ""][0]
							_conditionType: criterion.condition.type
							_conditionStatus: [if criterion.condition.status != _|_ {criterion.condition.status}, "True"][0]
							// Search through all outputs for matching resource
							_matchingResources: [ for outputKey, resource in context.outputs 
								if resource.kind == _targetKind && 
									(_targetName == "" || resource.metadata.name == _targetName) { 
									resource 
								} 
							]
							if len(_matchingResources) > 0 {
								_resource: _matchingResources[0]
								if _resource.status.conditions != _|_ {
									// Look for matching condition
									_matchingConditions: [ for cond in _resource.status.conditions 
										if cond.type == _conditionType && cond.status == _conditionStatus { 
											cond 
										} 
									]
									result: len(_matchingConditions) > 0
								}
								if _resource.status.conditions == _|_ {
									result: false
								}
							}
							if len(_matchingResources) == 0 {
								result: false
							}
						} ]
						_failedCriteria: [ for r in _criteriaResults if r.result == false { r } ]
						result: len(_failedCriteria) == 0
					}
					if parameter.healthStatus == _|_ || len(_criteria) == 0 {
						result: true
					}
				}
				isHealth: _healthCheck.result
				"""#
			customStatus: #"""
				if context.status.healthy {
					message: "Deployed"
				}
				if !context.status.healthy {
					message: "Deploying"
				}
				"""#
		}
	}
}

template: {
	output:  _
	outputs: _

	parameter: {
		// Chart source configuration
		chart: {
			// Chart location - automatically detected based on format:
			// - OCI: "oci://ghcr.io/org/charts/app"
			// - Direct URL: "https://example.com/charts/app-1.0.0.tgz"
			// - Repo chart: "postgresql" (requires repoURL to be set)
			source: string

			// Repository URL for repository-based charts
			repoURL?: string

			// Version/tag for repository and OCI charts (ignored for direct URLs)
			version?: string | *"latest"

			// Authentication for private chart repositories.
			//
			// The referenced Secret MUST be one of:
			//   - kubernetes.io/basic-auth       (keys: username, password)
			//   - kubernetes.io/dockerconfigjson (key:  .dockerconfigjson)
			//   - kubernetes.io/tls              (keys: tls.crt, tls.key; optional ca.crt)
			//   - Opaque                         (keys: username+password OR token,
			//                                     optionally caFile/certFile/keyFile/insecureSkipTLS,
			//                                     plus insecurePlainHTTP for OCI sources only)
			//
			// Bearer tokens (RFC 6750) are honored on any HTTPS chart source
			// (Helm repositories and direct .tgz URLs).
			// They MUST NOT be combined with insecureSkipTLS (RFC 6750 mandates TLS),
			// MUST NOT be set alongside basic-auth keys in the same Secret, and
			// MUST NOT be used with OCI sources (the registry performs its own
			// Basic->Bearer exchange per the OCI Distribution Spec).
			//
			// Token values are passed opaquely per RFC 7519; KubeVela does not
			// decode, validate, or inspect JWT structure or claims. Token freshness,
			// audience, and revocation remain the user's responsibility.
			//
			// The Secret MUST live in the Application namespace. Any other is
			// rejected, the release namespace included (mirrors the valuesFrom
			// policy).
			//
			// Leave auth.secretRef out to use a Helm registry added with
			// `vela helm registry add`: a registry whose URL serves the chart and
			// that allows the Application's namespace supplies its credentials.
			// auth.secretRef, when set, always wins.
			auth?: {
				// Reference to a Kubernetes Secret containing credentials.
				secretRef?: {
					// Secret name.
					name: string
					// Secret namespace. MAY be omitted (defaults to the Application namespace).
					namespace?: string
				}
			}
		}

		// Release configuration (optional - uses context defaults)
		release?: {
			// Release name (defaults to component name)
			name?: string | *context.name
			// Target namespace (defaults to Application namespace)
			namespace?: string | *context.namespace
		}

		// +usage=Inline values merged with the highest priority; override everything in valuesFrom.
		values?: {...}

		// +usage=Additional values sources merged in array order. Later entries override earlier ones on conflict, and inline `values` override everything in valuesFrom. Deep-merges map keys; arrays are replaced (not concatenated); null is preserved. On every reconcile the controller computes a content fingerprint over all referenced sources and folds it into the workflow revision; an external edit to a referenced ConfigMap/Secret triggers a `helm upgrade` on the next reconcile (default resync ~5 min). Sources are read from the control-plane cluster regardless of where the chart is deployed. Suppressed when the `app.oam.dev/publishVersion` annotation is set so explicit pins remain hard.
		valuesFrom?: [...{
			// +usage=Source kind. Only Secret and ConfigMap are supported; OCIRepository is reserved for a future release.
			kind: "Secret" | "ConfigMap"
			// +usage=Name of the Secret or ConfigMap.
			name: string
			// +usage=Namespace of the Secret or ConfigMap. Defaults to, and MUST be, the Application's own namespace. Any other is rejected, the release namespace included, to prevent cross-tenant reads via the controller's cluster-wide RBAC.
			namespace?: string
			// +usage=Key inside .data whose value is parsed as YAML. Defaults to "values.yaml" (FluxCD / Helm convention). Only ConfigMap.data and Secret.data are read; ConfigMap.binaryData is rejected.
			key?: string
			// +usage=If true, a missing Secret/ConfigMap or missing key is skipped silently. Parse errors and permission errors still fail the render.
			optional?: bool | *false
		}]

		// Health status criteria - defines when the Helm deployment is considered healthy
		healthStatus?: [...{
			// Resource to check
			resource: {
				// Resource kind (e.g., "Deployment", "StatefulSet", "Job", "Service")
				kind: string
				// Optional: specific resource name (if not specified, checks first of kind)
				name?: string
			}
			// Health condition to verify.
			// The type must match an actual Kubernetes .status.conditions[].type value.
			// Common condition types by resource kind:
			//   Deployment:  "Available", "Progressing"
			//   StatefulSet: "Available"
			//   Pod:         "Ready", "ContainersReady", "Initialized", "PodScheduled"
			//   Job:         "Complete", "Failed"
			//   Node:        "Ready"
			// Note: resources without .status.conditions (e.g., Service, ConfigMap)
			// will always evaluate to unhealthy — do not use them as health criteria.
			condition: {
				type: string
				// Expected status (default: "True", use "False" for conditions like Progressing)
				status?: "True" | "False"
			}
		}]

		// Rendering options
		options?: {
			includeCRDs?: bool | *true // Install CRDs from the chart's crds/ directory
			// +ui:advanced
			skipTests?: bool | *true // Skip test resources
			// +ui:advanced
			skipHooks?:       bool | *false  // Skip hook resources
			createNamespace?: bool | *true   // Create namespace if it doesn't exist
			timeout?:         string | *"5m" // Rendering and wait timeout (Helm SDK uses one value for both)
			// +ui:advanced
			maxHistory?: int | *10     // Revisions to keep (upgrade-only; ignored on first install)
			atomic?:     bool | *false // Rollback on failure
			wait?:       bool | *false // Wait for resources to become ready
			// +ui:advanced
			force?: bool | *false // Force resource updates
			// +ui:advanced
			recreatePods?: bool | *false // Recreate pods (upgrade-only; ignored on first install)
			// +ui:advanced
			cleanupOnFail?: bool | *false // Cleanup on failure (upgrade-only; ignored on first install)

			// Cache configuration
			// +ui:advanced
			cache?: {
				// Cache key prefix (defaults to "{context.appName}-{context.name}")
				// Examples: "shared", "dev-cluster", "prod-env"
				key?: string
				// TTL for this specific chart (overrides automatic detection)
				// Examples: "24h", "5m", "30s", "0" (disable cache)
				ttl?: string
				// Or specify different TTLs for immutable vs mutable versions.
				// When omitted, the controller's cluster-wide defaults apply
				// (--helm-cache-immutable-ttl default "24h",
				// --helm-cache-mutable-ttl default "5m").
				immutableTTL?: string // TTL for semantic versions (1.2.3, v2.0.0)
				mutableTTL?:   string // TTL for mutable tags (latest, dev, main)
			}

			// Post-rendering transformations applied after Helm renders manifests
			// but before KubeVela stamps its ownership labels. kustomize runs first,
			// then cue, then KubeVela's labels, so neither can patch the labels away.
			postRender?: {
				// +usage=CUE template evaluated once per rendered resource, with that resource bound to context.resource. Its `patch` field is merged back into the resource with trait patch semantics. Producing no `patch` leaves the resource untouched.
				cue?: {
					template: string
				}
				// +usage=Kustomize patches applied to rendered manifests. All sub-fields are optional.
				kustomize?: {
					// +usage=JSON 6902 or strategic-merge patches (preferred). Each entry needs an inline patch string. target is optional, since a strategic-merge patch names its resource itself.
					patches?: [...{
						target?: {
							kind?:      string
							name?:      string
							namespace?: string
							// +ui:advanced
							group?: string
							// +ui:advanced
							version?: string
							// +ui:advanced
							annotationSelector?: string
							// +ui:advanced
							labelSelector?: string
						}
						patch: string
					}]
					// +usage=Strategic-merge patches, each shaped like the resource to patch (deprecated in kustomize; prefer patches).
					patchesStrategicMerge?: [...{...}]
					// +usage=RFC 6902 JSON Patch operations (deprecated; prefer `patches`).
					patchesJson6902?: [...{
						target: {
							kind?:      string
							name?:      string
							namespace?: string
							group?:     string
							version?:   string
						}
						patch: string
					}]
					// +usage=Image tag and/or digest replacements.
					images?: [...{
						name:     string
						newName?: string
						newTag?:  string
						digest?:  string
					}]
					// +usage=Override replica counts by workload name.
					replicas?: [...{
						name:  string
						count: int & >=0
					}]
				}
			}
		}
	}

	// The release name and namespace default independently.
	_release: {
		name:      *context.name | string
		namespace: *context.namespace | string
		if parameter.release != _|_ {
			if parameter.release.name != _|_ {
				name: parameter.release.name
			}
			if parameter.release.namespace != _|_ {
				namespace: parameter.release.namespace
			}
		}
	}

	// Set default options with cache key
	_options: {
		if parameter.options != _|_ {
			parameter.options
		}
		if parameter.options != _|_ && parameter.options.cache == _|_ {
			cache: {
				key: "\(context.appName)-\(context.name)"
			}
		}
		if parameter.options == _|_ {
			cache: {
				key: "\(context.appName)-\(context.name)"
			}
		}
		if parameter.options != _|_ && parameter.options.cache != _|_ && parameter.options.cache.key == _|_ {
			cache: {
				parameter.options.cache
				key: "\(context.appName)-\(context.name)"
			}
		}
	}

	// Capture KubeVela runtime context BEFORE the $params block to avoid
	// CUE scoping collision: naming a field "context" inside $params would
	// cause inner "context.xxx" references to resolve to the field itself
	// (self-reference) instead of KubeVela's runtime context object.
	_velaContext: {
		appName:      context.appName
		appNamespace: context.appNamespace
		name:         context.name
		namespace:    context.namespace
		if context.cluster != _|_ {
			cluster: context.cluster
		}
	}

	// Render the Helm chart using the provider
	_rendered: helm.#Render & {
		$params: {
			chart:   parameter.chart
			release: _release
			if parameter.values != _|_ {
				values: parameter.values
			}

			if parameter.valuesFrom != _|_ {
				valuesFrom: parameter.valuesFrom
			}
			options: _options

			// Pass KubeVela ownership context so the provider can inject labels
			"context": _velaContext
		}
	}

	// Primary output: an audit ConfigMap that records release metadata.
	// This gives KubeVela a stable, predictable primary resource regardless
	// of what the Helm chart contains (chart rendering order is not guaranteed).
	output: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: {
			name:      "\(_release.name)-helm-release"
			namespace: _release.namespace
			labels: {
				"app.oam.dev/name":      context.appName
				"app.oam.dev/namespace": context.namespace
				"app.oam.dev/component": context.name
				// Preserve `helm.oam.dev/chart` as a label for selector
				// compatibility, but only when the source is a valid
				// Kubernetes label value (1-63 chars, alphanumeric +
				// `.-_`, starting and ending alphanumeric). OCI/HTTPS
				// URLs contain `://` and `/`, which are not legal in a
				// label value; for those sources the value lives only
				// in the annotation below.
				if parameter.chart.source =~ "^[A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?$" {
					"helm.oam.dev/chart": parameter.chart.source
				}
			}
			// Always carries the full chart source, including URLs that
			// exceed the label value limit or contain reserved characters.
			annotations: {
				"helm.oam.dev/chart": parameter.chart.source
			}
		}
		data: {
			chartSource:      parameter.chart.source
			releaseName:      _release.name
			releaseNamespace: _release.namespace
			if parameter.chart.repoURL != _|_ {
				repoURL: parameter.chart.repoURL
			}
			if parameter.chart.version != _|_ {
				chartVersion: parameter.chart.version
			}
			resourceCount: "\(len(_rendered.$returns.resources))"
		}
	}

	// All rendered Helm resources go into outputs with stable keys
	if _rendered.$returns.resources != _|_ {
		if len(_rendered.$returns.resources) > 0 {
			outputs: {
				for i, res in _rendered.$returns.resources {
					"helm-resource-\(i)": res
				}
			}
		}
	}
}
