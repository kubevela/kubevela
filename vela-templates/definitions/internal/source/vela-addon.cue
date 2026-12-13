import "vela/kube"

"vela-addon": {
	type: "source"
	annotations: {}
	labels: {}
	description: "Whether a KubeVela addon is installed and running, and the name and namespace of the Application it built - chain into vela-app for the detail. It lists the addon's Applications in vela-system (or the namespace given), so it is for Applications in that namespace; an Application elsewhere needs that namespace to grant it reads (definition.oam.dev/readable-from)."
}

template: {
	schema: {
		installed: bool
		running:   bool
		app:       string
		namespace: string
	}

	storage: {
		storageTTL:     "1m"
		onStaleFailure: "fail"
	}

	parameter: {
		// +usage=Name of the addon, as `vela addon list` reports it
		name: string
		// +usage=Namespace addon Applications are installed into. Set it where the chart was installed with a non-default systemDefinitionNamespace. An Application outside it needs it to grant reads with definition.oam.dev/readable-from.
		namespace: *"vela-system" | string
	}

	// interpolated, so the parameter's default is settled before it meets kube.#List's own default for filter.namespace
	_addonNamespace: "\(parameter.namespace)"

	_apps: kube.#List & {
		$params: {
			resource: {
				apiVersion: "core.oam.dev/v1beta1"
				kind:       "Application"
			}
			filter: {
				namespace: _addonNamespace
				matchingLabels: "addons.oam.dev/name": parameter.name
			}
		}
	}

	_items: *_apps.$returns.items | []
	_found: len(_items) > 0

	output: {
		installed: _found
		running: [
			if _found if (*_items[0].status.status | "") == "running" {true},
			false,
		][0]
		app: [
			if _found {_items[0].metadata.name},
			"",
		][0]
		namespace: _addonNamespace
	}
}
