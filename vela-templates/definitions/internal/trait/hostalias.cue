import (
	"list"
	"strings"
)

hostalias: {
	type: "trait"
	annotations: {}
	description: "Add host aliases on K8s pod for your workload which follows the pod spec in path 'spec.template'."
	attributes: {
		podDisruptive: false
		appliesToWorkloads: ["deployments.apps", "statefulsets.apps", "daemonsets.apps", "jobs.batch"]
	}
}
template: {
	// each IP appears once, in order: the pod's aliases first, then the trait's, with every hostname listed once.
	// The patch is checked without context, so its values reach the pod's aliases only through loop variables.
	let existing = [if context.output.spec.template.spec.hostAliases != _|_ {context.output.spec.template.spec.hostAliases}, []][0]

	// IPs and hostnames are keyed, so each is found once, in the order it first appears, without
	// comparing every pair of entries: the trait's hostnames by IP, and the pod's IPs.
	let wanted = {for a in parameter.hostAliases if a.ip != _|_ {(a.ip): {for h in a.hostnames {(h): true}}}}
	let existingIPs = {for e in existing {(e.ip): true}}
	errs: [for a in parameter.hostAliases if a.ip == _|_ {"a host alias needs an ip: \(strings.Join(a.hostnames, ", "))"}]
	patch: spec: template: spec: {
		// +patchStrategy=replace
		hostAliases: list.Concat([
			[for e in existing {
				// a pod's alias may have no hostnames
				let have = [if e.hostnames != _|_ {e.hostnames}, []][0]
				let haveSet = {for h in have {(h): true}}
				ip: e.ip
				hostnames: list.Concat([have, [if wanted[e.ip] != _|_ for h, _ in wanted[e.ip] if haveSet[h] == _|_ {h}]])
			}],
			[for addr, names in wanted if existingIPs[addr] == _|_ {
				ip: addr
				hostnames: [for h, _ in names {h}]
			}],
		])
	}
	parameter: {
		// +usage=Specify the hostAliases to add
		hostAliases: [...{
			ip: string
			hostnames: [...string]
		}]
	}
}
