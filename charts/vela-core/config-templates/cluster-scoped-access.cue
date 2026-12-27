// Access rules: cluster-scoped kinds matched namespaces may write, read, or
// refer to from ref-objects components. Honoured only in the system
// definition namespace. vela-core reads the Config's properties; the template
// renders nothing.
metadata: {
	name:        "cluster-scoped-access"
	alias:       "Cluster-scoped Access"
	description: "Lets matched namespaces write, read or refer to cluster-scoped kinds."
	scope:       "namespace"
	sensitive:   false
}

#Selector: {
	// +usage=Labels the namespace must carry, all of them
	matchLabels?: [string]: string
	// +usage=Namespace names or globs (team-*); a glob needs a literal character, and vela-system and kube-* are matched only by their exact name
	names?: [...string]
}

template: {
	parameter: {
		rules?: [...{
			// +usage=Names the rule in logs, Events and the metric
			name: string
			// +usage=The namespaces the rule applies to
			namespaces: #Selector
			// +usage=Kinds to write, as Kind.version[.group], or *.<group> for every kind in the groups under it (not under k8s.io, oam.dev or kubevela.io)
			write?: [...string]
			// +usage=Kinds to read, in the same format
			read?: [...string]
			// +usage=Kinds ref-objects components may refer to, in the same format
			refObjects?: [...string]
			// +usage=Log, record an Event and count every use
			report?: bool
			// +usage=A date (2027-03-01) or RFC 3339 time after which the rule is ignored
			expires?: string
		}]
	}
}
