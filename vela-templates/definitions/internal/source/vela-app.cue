import (
	"encoding/json"

	"vela/kube"
)

"vela-app": {
	type: "source"
	annotations: {}
	labels: {}
	description: "The status of another KubeVela Application - phase, overall health, workflow state, and per-component status broken down by the cluster each is placed in; for a crate's Application, the crate version, the registry, range and revision it was read at, which of its lines installed and the definition module each line was read from. It reads the Application's status, and a crate Application's labels and annotations; never its spec."
}

template: {
	schema: {
		name:      string
		namespace: string
		phase:     string
		healthy:   bool
		revision?: string
		workflow?: {
			mode:       string
			phase:      string
			suspend:    bool
			terminated: bool
			finished:   bool
			message:    string
		}
		components: [...string]
		clusters: [...string]
		crate?: {
			name:    string
			version: string
			lines: [string]: bool
			lineSources: [string]: {
				name:      string
				version:   string
				registry?: string
				range?:    string
				revision?: string
			}
			origin?: {
				name:      string
				version:   string
				registry?: string
				range?:    string
				revision?: string
			}
		}
		services: [string]: {
			healthy: bool
			clusters: [string]: {
				healthy:   bool
				message:   string
				namespace: string
			}
		}
	}

	storage: {
		storageTTL:     "1m"
		onStaleFailure: "fail"
	}

	parameter: {
		// +usage=Name of the Application to read
		name: string
		// +usage=Namespace it lives in. Defaults to the consuming Application's own.
		namespace?: string
	}

	_ns: [
		if parameter.namespace != _|_ {parameter.namespace},
		// The consuming Application's namespace, not the one its component is placed in.
		context.appNamespace,
	][0]

	_app: kube.#Get & {
		$params: resource: {
			apiVersion: "core.oam.dev/v1beta1"
			kind:       "Application"
			metadata: {
				name:      parameter.name
				namespace: _ns
			}
		}
	}

	_status: *_app.$returns.status | {}
	_labels: *_app.$returns.metadata.labels | {}
	_annos: *_app.$returns.metadata.annotations | {}
	_services: *_status.services | []

	_placed: [for s in _services {
		name: s.name
		cluster: [if (*s.cluster | "") != "" {*s.cluster | ""}, "local"][0]
		healthy:   s.healthy
		message:   *s.message | ""
		namespace: *s.namespace | ""
	}]

	// Each component's placements in order, keyed by name and then position, so a
	// component's are found without scanning every placement.
	_placedByName: {for i, p in _placed {"\(p.name)": "\(i)": p}}
	_names: [for n, _ in _placedByName {n}]
	// Keyed to true, not to p.cluster: a key every placement in a cluster sets to a
	// computed value costs the evaluator quadratic time in their number.
	_clusters: [for c, _ in {for p in _placed {"\(p.cluster)": true}} {c}]

	output: {
		name:      parameter.name
		namespace: _ns
		phase:     *_status.status | "unknown"
		healthy: len(_services) > 0 && len([for s in _services if !s.healthy {s}]) == 0
		if _status.latestRevision != _|_ {
			revision: _status.latestRevision.name
		}
		if _status.workflow != _|_ {
			workflow: {
				mode:       *_status.workflow.mode | ""
				phase:      *_status.workflow.status | "unknown"
				suspend:    *_status.workflow.suspend | false
				terminated: *_status.workflow.terminated | false
				finished:   *_status.workflow.finished | false
				message:    *_status.workflow.message | ""
			}
		}
		if _labels["definition.oam.dev/crate"] != _|_ {
			crate: {
				name: _labels["definition.oam.dev/crate"]
				// definition.oam.dev/crate-version is 1.12.0-alpha.3's spelling of
				// crates.oam.dev/version, read until v1.13.
				version: [
					if _annos["crates.oam.dev/version"] != _|_ {_annos["crates.oam.dev/version"]},
					if _annos["definition.oam.dev/crate-version"] != _|_ {_annos["definition.oam.dev/crate-version"]},
					"",
				][0]
				lines: [
					if _annos["crates.oam.dev/lines"] != _|_ {json.Unmarshal(_annos["crates.oam.dev/lines"])},
					{},
				][0]
				lineSources: [
					if _annos["crates.oam.dev/line-sources"] != _|_ {json.Unmarshal(_annos["crates.oam.dev/line-sources"])},
					{},
				][0]
				if _annos["crates.oam.dev/origin"] != _|_ {
					origin: json.Unmarshal(_annos["crates.oam.dev/origin"])
				}
			}
		}
		components: _names
		clusters:   _clusters
		services: {
			for n, placements in _placedByName {
				"\(n)": {
					healthy: len([for _, p in placements if !p.healthy {p}]) == 0
					clusters: {
						for _, p in placements {
							"\(p.cluster)": {
								healthy:   p.healthy
								message:   p.message
								namespace: p.namespace
							}
						}
					}
				}
			}
		}
	}
}
