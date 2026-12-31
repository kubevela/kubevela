package application

// #Get reads one Application: its phase, health, components and workflow. An
// Application that does not exist is found: false, not an error.
#Get: {
	#do:       "get"
	#provider: "application"

	// +usage=The params of this action
	$params: {
		// +usage=Name of the Application
		name: string
		// +usage=Namespace it lives in. Defaults to the namespace of the Application this is called for
		namespace?: string
	}

	// +usage=The Application
	$returns?: {
		#Summary
		// +usage=Whether the Application exists. When it does not, its name and namespace are set and the rest is empty
		found: bool
		// +usage=The components of its spec, in order
		components: [...{
			name: string
			type: string
		}]
		// +usage=The health of each component in each place it is deployed
		services: [...{
			name:      string
			cluster:   string
			namespace: string
			healthy:   bool
			message:   string
			traits: [...{
				type:    string
				healthy: bool
				// +usage=The trait is waiting to be applied, so healthy says nothing yet
				pending: bool
				message: string
			}]
		}]
		// +usage=The workflow of the last run. Absent before the first
		workflow?: {
			mode:       string
			phase:      string
			suspended:  bool
			terminated: bool
			finished:   bool
			message:    string
			steps: [...{
				#Step
				subSteps: [...#Step]
			}]
		}
	}
}

// #List reads the Applications of one namespace, sorted by name.
#List: {
	#do:       "list"
	#provider: "application"

	// +usage=The params of this action
	$params: {
		// +usage=Namespace to list. Defaults to the namespace of the Application this is called for
		namespace?: string
		// +usage=Labels an Application must carry
		labels?: [string]: string
	}

	// +usage=The Applications
	$returns?: {
		applications: [...#Summary]
	}
}

// #Revisions reads an Application's revisions, oldest first. An Application
// that does not exist, or has none, returns an empty list.
#Revisions: {
	#do:       "revisions"
	#provider: "application"

	// +usage=The params of this action
	$params: {
		// +usage=Name of the Application
		name: string
		// +usage=Namespace it lives in. Defaults to the namespace of the Application this is called for
		namespace?: string
	}

	// +usage=The revisions
	$returns?: {
		revisions: [...{
			// +usage=Name of the ApplicationRevision
			name: string
			// +usage=The number it ends in
			revision: int
			// +usage=The publishVersion it was made with, empty when none was set
			publishVersion: string
			// +usage=Whether its workflow finished successfully
			succeeded: bool
			// +usage=When it was made, RFC 3339 in UTC
			createdAt: string
		}]
	}
}

// #Summary is the state of one Application.
#Summary: {
	name:      string
	namespace: string
	labels: [string]: string
	// +usage=The phase the controller recorded, such as running or runningWorkflow
	phase: string
	// +usage=Whether every component and trait is healthy and no workflow step failed
	healthy: bool
	// +usage=Whether the status is older than the spec, so phase and healthy describe the version before it
	stale: bool
	// +usage=Name of the latest ApplicationRevision
	revision: string
	// +usage=The publishVersion annotation, empty when none is set
	publishVersion: string
	// +usage=When it was created, RFC 3339 in UTC
	createdAt: string
	...
}

// #Step is the state of one workflow step.
#Step: {
	name:    string
	type:    string
	phase:   string
	reason:  string
	message: string
	...
}
