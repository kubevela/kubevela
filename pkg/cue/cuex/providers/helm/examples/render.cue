// Install a Helm chart from a component template and emit its objects as the component's outputs, the way the
// built-in helmchart component type does.
import "vela/helm"

chart: helm.#Render & {
	$params: {
		chart: {
			source:  "podinfo"
			repoURL: "https://stefanprodan.github.io/podinfo"
			version: "6.7.1"
		}
		release: {
			name:      "podinfo"
			namespace: "default"
		}
		values: replicaCount: 2
		options: {
			includeCRDs: true
			timeout:     "5m"
		}
	}
}

if chart.$returns != _|_ {
	outputs: {
		for i, r in chart.$returns.resources {
			"helm-resource-\(i)": r
		}
	}
}
