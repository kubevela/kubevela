// Access rules: reads and writes into other namespaces, the reading of their
// Configs, and the limits on what tenants may share. Honoured only in the
// system definition namespace. vela-core reads the Config's properties; the
// template renders nothing.
metadata: {
	name:        "namespace-access"
	alias:       "Namespace Access"
	description: "Lets matched namespaces read and write into other namespaces, and limits what tenants may share."
	scope:       "namespace"
	sensitive:   false
}

#Selector: {
	// +usage=Labels the namespace must carry, all of them
	matchLabels?: [string]: string
	// +usage=Namespace names or globs (team-*); a glob needs a literal character, and vela-system and kube-* are matched only by their exact name
	names?: [...string]
}

#Peers: {
	// +usage=The namespaces given access
	namespaces: #Selector
	// +usage=Kinds not covered, as Kind.version[.group]
	except?: [...string]
}

#Limit: {
	// +usage=Whether tenants may share at all
	enabled?: bool
	// +usage=The only namespaces tenants may share with
	within?: #Selector
}

#Rule: {
	// +usage=Names the rule in logs, Events and the metric
	name: string
	// +usage=The namespaces the rule applies to
	namespaces: #Selector
	// +usage=Log, record an Event and count every use
	report?: bool
	// +usage=A date (2027-03-01) or RFC 3339 time after which the rule is ignored
	expires?: string
}

template: {
	parameter: {
		// +usage=Opens the matched namespaces to others
		rules?: [...{
			#Rule

			// +usage=Who may read objects in the matched namespaces
			readableFrom?: #Peers
			// +usage=Who may write objects in the matched namespaces
			writableFrom?: #Peers
		}]
		// +usage=What tenants may share of their objects through namespace-sharing; Config sharing has its own limit, configs.sharing
		sharing?: #Limit
		// +usage=The reading of Configs, a permission of its own
		configs?: {
			rules?: [...{
				#Rule

				// +usage=Who may read Configs in the matched namespaces
				readableFrom: #Selector
				// +usage=Config templates covered
				templates?: [...string]
				// +usage=Config names covered
				configs?: [...string]
			}]
			// +usage=What tenants may share of their Configs through namespace-sharing, apart from the objects limit
			sharing?: #Limit
		}
	}
}
