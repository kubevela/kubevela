// Access rules: opens the namespace the Config is in, and only that, to the
// namespaces it names. Writing one needs update on the Namespace. vela-core
// reads the Config's properties; the template renders nothing.
metadata: {
	name:        "namespace-sharing"
	alias:       "Namespace Sharing"
	description: "Lets named namespaces read or write this namespace's objects, or read its Configs."
	scope:       "system"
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

template: {
	parameter: {
		// +usage=Who may read this namespace's objects
		readableBy?: #Peers
		// +usage=Who may write this namespace's objects
		writableBy?: #Peers
		// +usage=Who may read this namespace's Configs, a permission of its own
		configs?: [...{
			namespaces: #Selector
			// +usage=Config templates covered
			templates?: [...string]
			// +usage=Config names covered
			configs?: [...string]
		}]
	}
}
