// Fetch the last lines a container logged, with timestamps, to show in a log view.
import "vela/query"

logs: query.#CollectLogsInPod & {
	$params: {
		cluster:   "prod-eu"
		namespace: "shop"
		pod:       "frontend-7d9c6b5f4-x2lqk"
		options: {
			container:  "frontend"
			tailLines:  100
			timestamps: true
		}
	}
}

if logs.$returns.outputs != _|_ {
	status: logs.$returns.outputs
}
