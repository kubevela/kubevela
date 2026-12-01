package crate

#Render: {
	#do:       "render"
	#provider: "crate"

	$params: {
		crate:     string
		registry:  *"" | string
		namespace: *"" | string
		version:   *"" | string
		runtimeClusters?: {
			clusters?: [...string]
			clusterLabelSelector?: [string]: string
			allowEmpty?:           bool
		}
		// placement is 1.12.0-alpha.3's spelling of runtimeClusters, read until v1.13.
		placement?: {
			clusters?: [...string]
			clusterLabelSelector?: [string]: string
			allowEmpty?:           bool
		}
		parameters?: {...}
		onlyLines?: [...string]
		skipLines?: [...string]
		// lines is refused, naming onlyLines and skipLines.
		lines?: [string]:           bool
		deprecatedLines?: [string]: string
		auxiliary?:                 bool
	}
	$returns?: {
		application: {...}
		...
	}
	...
}
