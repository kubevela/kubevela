package addon

#Render: {
	#do:       "render"
	#provider: "addon"

	$params: {
		addon:    string
		version:  *"" | string
		registry: *"" | string
		properties: {...}
		skipVersionValidate: *false | bool
		// Namespace of the Application that installs the addon; the addon's
		// crates install their definitions into it.
		namespace: *"" | string
		// Where the installer wants the addon. Absent means the addon places
		// itself, if at all.
		placement?: {
			clusters?: [...string]
			clusterLabelSelector?: [string]: string
			allowEmpty?: bool
		}
		// Breaking upgrade boundaries, named by the addon, that the
		// installer accepts crossing.
		acknowledge?: [...string]
	}
	$returns?: {
		resolvedVersion: string
		registry:        string
		application: {...}
		...
	}
	...
}
