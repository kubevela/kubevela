package cluster

// #Get reads one cluster KubeVela deploys to. A cluster that is not joined is
// found: false, not an error. Only definitions installed in vela-system may
// call it.
#Get: {
	#do:       "get"
	#provider: "cluster"

	// +usage=The params of this action
	$params: {
		// +usage=Name of the cluster. The one KubeVela runs on is "local"
		name: string
	}

	// +usage=The cluster
	$returns?: {
		#Cluster

		// +usage=Whether the cluster is joined. When it is not, its name is set and the rest is empty
		found: bool
	}
}

// #List reads the clusters KubeVela deploys to: "local" first, then the joined
// ones by name. Only definitions installed in vela-system may call it.
#List: {
	#do:       "list"
	#provider: "cluster"

	// +usage=The params of this action
	$params: {
		// +usage=Labels a cluster must carry. "local" carries none, so any label leaves it out
		labels?: [string]: string
	}

	// +usage=The clusters
	$returns?: {
		clusters: [...#Cluster]
	}
}

// #Cluster is one cluster, without its endpoint or credentials.
#Cluster: {
	name: string
	// +usage=The display name it was given, empty when none is set
	alias: string
	labels: [string]: string
	// +usage=Whether KubeVela may deploy to it. An Open Cluster Management cluster is false until the hub accepts it
	accepted: bool
	...
}
