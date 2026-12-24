import "strconv"

"k8s-update-strategy": {
	alias: ""
	annotations: {}
	attributes: {
		appliesToWorkloads: ["deployments.apps", "statefulsets.apps", "daemonsets.apps"]
		conflictsWith: []
		podDisruptive:   false
		workloadRefPath: ""
	}
	description: "Set k8s update strategy for Deployment/DaemonSet/StatefulSet"
	labels: {}
	type: "trait"
}

template: {
	let given = {
		if parameter.strategy.rollingStrategy != _|_ {
			parameter.strategy.rollingStrategy
		}
	}

	// The API server takes a count only as a number, and a string only as a percentage.
	#Bound: {
		in: string
		out: [if in =~ "^[0-9]+$" {strconv.Atoi(in)}, in][0]
	}
	let surge = [if given.maxSurge != _|_ {given.maxSurge}, ""][0]
	let unavailable = [if given.maxUnavailable != _|_ {given.maxUnavailable}, ""][0]
	let zero = "^0+%?$"

	let rolling = {
		maxSurge: (#Bound & {in: [if surge != "" {surge}, "25%"][0]}).out
		maxUnavailable: (#Bound & {in: [if unavailable != "" {unavailable}, "25%"][0]}).out
		partition: [if given.partition != _|_ {given.partition}, 0][0]
	}

	// The API server wants exactly one of a DaemonSet's bounds above zero, so the one left out follows the other.
	let daemonRolling = {
		maxSurge: (#Bound & {in: [
			if surge != "" {surge},
			if unavailable =~ zero {"25%"},
			"0",
		][0]}).out
		maxUnavailable: (#Bound & {in: [
			if unavailable != "" {unavailable},
			if surge != "" && surge !~ zero {"0"},
			"25%",
		][0]}).out
	}
	patch: {
		spec: {
			if parameter.targetKind == "Deployment" && parameter.strategy.type != "OnDelete" {
				// +patchStrategy=retainKeys
				strategy: {
					type: parameter.strategy.type
					if parameter.strategy.type == "RollingUpdate" {
						rollingUpdate: {
							maxSurge:       rolling.maxSurge
							maxUnavailable: rolling.maxUnavailable
						}
					}
				}
			}

			if parameter.targetKind == "StatefulSet" && parameter.strategy.type != "Recreate" {
				// +patchStrategy=retainKeys
				updateStrategy: {
					type: parameter.strategy.type
					if parameter.strategy.type == "RollingUpdate" {
						rollingUpdate: {
							partition: rolling.partition
						}
					}
				}
			}

			if parameter.targetKind == "DaemonSet" && parameter.strategy.type != "Recreate" {
				// +patchStrategy=retainKeys
				updateStrategy: {
					type: parameter.strategy.type
					if parameter.strategy.type == "RollingUpdate" {
						rollingUpdate: {
							maxSurge:       daemonRolling.maxSurge
							maxUnavailable: daemonRolling.maxUnavailable
						}
					}
				}
			}

		}}
	parameter: {
		// +usage=Specify the apiVersion of target
		targetAPIVersion: *"apps/v1" | string
		// +usage=Specify the kind of target
		targetKind: *"Deployment" | "StatefulSet" | "DaemonSet"
		// +usage=Specify the strategy of update
		strategy: {
			// +usage=Specify the strategy type
			type: *"RollingUpdate" | "Recreate" | "OnDelete"
			// +usage=Specify the parameters of rolling update strategy
			rollingStrategy?: {
				// +usage=Pods started above the wanted number, a count ("1") or a percentage ("25%"). 25% when left out, and 0 for a DaemonSet unless maxUnavailable is 0. Not for a StatefulSet
				maxSurge?: string
				// +usage=Pods that may be down during the update, a count ("1") or a percentage ("25%"). 25% when left out, and 0 for a DaemonSet with a maxSurge. Not for a StatefulSet
				maxUnavailable?: string
				// +usage=For a StatefulSet, update only the pods numbered this and above
				partition: *0 | int
			}
		}
	}
}
