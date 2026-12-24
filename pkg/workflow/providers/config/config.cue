// config.cue

#CreateConfig: {
	#do:       "create"
	#provider: "config"

	$params: {
		name:      string
		namespace: string
		template?: string
		config: {
			...
		}
	}
}

#DeleteConfig: {
	#do:       "delete"
	#provider: "config"

	$params: {
		name:      string
		namespace: string
	}
}

// #ReadConfig reads a config's properties, and fails when it does not exist.
// #Get also says whether the config exists and has been rendered.
#ReadConfig: {
	#do:       "read"
	#provider: "config"

	$params: {
		name:      string
		namespace: string
	}

	$returns: {
		config: {...}
	}
}

// #ListConfig reads the configs of one template in a namespace. #List can read
// those of every template, and gives the phase of each.
#ListConfig: {
	#do:       "list"
	#provider: "config"

	$params: {
		// Must query with the template
		template:  string
		namespace: string
	}

	$returns: {
		configs: [...{...}]
	}
}
