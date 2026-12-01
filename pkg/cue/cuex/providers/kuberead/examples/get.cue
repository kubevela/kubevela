// Read a ConfigMap's data from a SourceDefinition's template, so Applications can use it as a source.
// Sources import this read-only vela/kube, which has no #Apply or #Patch.
import "vela/kube"

parameter: name: string

configMap: kube.#Get & {
	$params: resource: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: {
			name:      parameter.name
			namespace: "default"
		}
	}
}

output: data: configMap.$returns.data
