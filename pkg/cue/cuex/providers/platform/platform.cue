package platform

// #Info reads the version and feature gates of the KubeVela that evaluates the
// template: the controller, in a cluster. Only definitions installed in
// vela-system may call it.
#Info: {
	#do:       "info"
	#provider: "platform"

	// +usage=The params of this action
	$params: {}

	// +usage=The installation
	$returns?: {
		// +usage=The KubeVela version, such as v1.13.0
		version: string
		// +usage=The commit it was built from
		revision: string
		// +usage=The namespace KubeVela's own definitions are installed in
		namespace: string
		// +usage=Whether each of KubeVela's feature gates is on
		featureGates: [string]: bool
	}
}

// #Definitions reads the definitions of one type, sorted by name. Only
// definitions installed in vela-system may call it.
#Definitions: {
	#do:       "definitions"
	#provider: "platform"

	// +usage=The params of this action
	$params: {
		// +usage=Which definitions to read
		type: "component" | "trait" | "policy" | "workflow-step" | "source"
		// +usage=Namespace they are installed in. Defaults to vela-system
		namespace?: string
		// +usage=Labels a definition must carry
		labels?: [string]: string
	}

	// +usage=The definitions
	$returns?: {
		definitions: [...#InstalledDefinition]
	}
}

// #Definition reads one definition and the schema of its parameters. One that
// is not installed is found: false, not an error. Only definitions installed
// in vela-system may call it.
#Definition: {
	#do:       "definition"
	#provider: "platform"

	// +usage=The params of this action
	$params: {
		// +usage=The type of the definition
		type: "component" | "trait" | "policy" | "workflow-step" | "source"
		// +usage=Its name, as an Application writes it and without a version
		name: string
		// +usage=Namespace it is installed in. Defaults to vela-system
		namespace?: string
	}

	// +usage=The definition
	$returns?: {
		#InstalledDefinition

		// +usage=Whether the definition is installed. When it is not, what was asked for is set and the rest is empty
		found: bool
		// +usage=The JSON Schema of its parameters. Absent when it could not be read, and message says why
		parameters?: {...}
		// +usage=The parameters that must be given, being required and without a default
		required: [...string]
		// +usage=Why parameters is absent, or what it may lack. Empty otherwise
		message: string
	}
}

// #Addons reads the enabled addons, sorted by name. Only definitions installed
// in vela-system may call it.
#Addons: {
	#do:       "addons"
	#provider: "platform"

	// +usage=The params of this action
	$params: {}

	// +usage=The addons
	$returns?: {
		addons: [...#EnabledAddon]
	}
}

// #Addon reads one addon. One that is not enabled is found: false, not an
// error. Only definitions installed in vela-system may call it.
#Addon: {
	#do:       "addon"
	#provider: "platform"

	// +usage=The params of this action
	$params: {
		// +usage=Name of the addon
		name: string
	}

	// +usage=The addon
	$returns?: {
		#EnabledAddon

		// +usage=Whether the addon is enabled. When it is not, its name is set and the rest is empty
		found: bool
	}
}

// #Crates reads the installed crates, sorted by name. Only definitions
// installed in vela-system may call it.
#Crates: {
	#do:       "crates"
	#provider: "platform"

	// +usage=The params of this action
	$params: {}

	// +usage=The crates
	$returns?: {
		crates: [...{
			name: string
			// +usage=The version installed. Empty when its definitions were applied by hand
			version: string
			// +usage=The crate registry it came from
			registry: string
			// +usage=The addon that installed it, empty when none did
			addon: string
			lines: [...{
				// +usage=The line, such as v1alpha1
				apiVersion: string
				// +usage=installed, pending, deprecated, retired or off
				state: string
				// +usage=The definitions installed, as an Application names them
				definitions: [...string]
			}]
		}]
	}
}

// #InstalledDefinition is one installed definition.
#InstalledDefinition: {
	// +usage=What an Application writes as the type
	name: string
	// +usage=The name of the object, which differs for a crate's definition
	objectName: string
	type:       string
	namespace:  string
	labels: [string]: string
	description: string
	// +usage=The version the definition declares, empty when it declares none
	version: string
	// +usage=Name of its latest DefinitionRevision
	revision:   string
	deprecated: bool
	...
}

// #EnabledAddon is the state of one enabled addon.
#EnabledAddon: {
	name:    string
	version: string
	// +usage=The addon registry it came from
	registry: string
	// +usage=The phase of the Application that installs it, such as running
	phase: string
	// +usage=Whether everything it installed is healthy
	healthy: bool
	...
}
