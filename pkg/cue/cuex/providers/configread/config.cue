package config

// #Get reads one Config: its phase, its properties, and references to the
// objects its ConfigTemplate rendered. A Config that does not exist is found:
// false, not an error. A sensitive one is refused.
#Get: {
	#do:       "get-config"
	#provider: "config"

	// +usage=The params of this action
	$params: {
		// +usage=Name of the Config
		name: string
		// +usage=Namespace it lives in. Defaults to the namespace of the Application this is called for
		namespace?: string
	}

	// +usage=The Config
	$returns?: {
		#Summary

		// +usage=Whether the Config exists. When it does not, its name and namespace are set and the rest is empty
		found: bool
		// +usage=Why the controller could not render it, when the phase is Error
		message: string
		// +usage=Reference to the Secret that holds it. Absent until the phase is Available
		output?: #ObjectRef
		// +usage=References to the other objects its template rendered, by the names the template gave them
		outputs: [string]: #ObjectRef
	}
}

// #List reads the Configs of one namespace, sorted by name.
#List: {
	#do:       "list-configs"
	#provider: "config"

	// +usage=The params of this action
	$params: {
		// +usage=Namespace to list. Defaults to the namespace of the Application this is called for
		namespace?: string
		// +usage=Only the Configs of this template, as name or namespace/name. The namespace defaults to vela-system
		template?: string
	}

	// +usage=The Configs
	$returns?: {
		configs: [...{
			#Summary

			// +usage=The Config is sensitive, so its properties are left out
			sensitive: bool
		}]
	}
}

// #Template reads one ConfigTemplate and the schema of the properties it
// takes. One that does not exist is found: false, not an error.
#Template: {
	#do:       "get-template"
	#provider: "config"

	// +usage=The params of this action
	$params: {
		// +usage=Name of the ConfigTemplate
		name: string
		// +usage=Namespace it lives in. Defaults to vela-system
		namespace?: string
	}

	// +usage=The ConfigTemplate
	$returns?: {
		#TemplateSummary

		// +usage=Whether the template exists. When it does not, its name and namespace are set and the rest is empty
		found: bool
		// +usage=Why the controller could not read it, when the phase is Error
		message: string
		// +usage=OpenAPI schema of the properties. Absent until the phase is Available
		schema?: {...}
	}
}

// #Templates reads the ConfigTemplates of one namespace, sorted by name: all
// of them in the Application's own namespace, or in one whose templates its
// user may list, and otherwise those in vela-system any namespace may use.
#Templates: {
	#do:       "list-templates"
	#provider: "config"

	// +usage=The params of this action
	$params: {
		// +usage=Namespace to list. Defaults to vela-system
		namespace?: string
	}

	// +usage=The ConfigTemplates
	$returns?: {
		templates: [...#TemplateSummary]
	}
}

#Summary: {
	// +usage=Name of the Config
	name: string
	// +usage=Namespace it lives in
	namespace:   string
	alias:       string
	description: string
	// +usage=Available, Pending while the controller has yet to render its current spec, or Error
	phase: string
	// +usage=The ConfigTemplate it is made from. The name is empty when there is none
	template: {
		name:       string
		namespace?: string
	}
	// +usage=The properties it was given. Empty until the phase is Available
	properties: {...}
}

#TemplateSummary: {
	// +usage=Name of the ConfigTemplate
	name: string
	// +usage=Namespace it lives in
	namespace:   string
	alias:       string
	description: string
	// +usage=system when Configs in any namespace may use it, or namespace
	scope: string
	// +usage=The properties of Configs made from it cannot be read back
	sensitive: bool
	// +usage=Available, Pending while the controller has yet to read it, or Error
	phase: string
}

// #ObjectRef identifies an object without carrying it.
#ObjectRef: {
	apiVersion: string
	kind:       string
	name:       string
	namespace?: string
}
