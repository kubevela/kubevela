// Find the Application an addon was installed with, by its label, from a SourceDefinition's template.
// Sources import this read-only vela/kube, which has no #Apply or #Patch.
import "vela/kube"

apps: kube.#List & {
	$params: {
		resource: {
			apiVersion: "core.oam.dev/v1beta1"
			kind:       "Application"
		}
		filter: {
			namespace: "vela-system"
			matchingLabels: "addons.oam.dev/name": "fluxcd"
		}
	}
}

items: *apps.$returns.items | []
output: installed: len(items) > 0
