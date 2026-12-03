// Line v2 of the toolkit crate, on Kubernetes 1.30 or later. A version it
// cannot read, as in a render with no cluster, does not rule it out.
apiVersion: "v2"
_minor:     context.cluster.kubernetesVersion.minor
enabled:    parameter.next && (_minor == 0 || _minor >= 30)
system: featureGates: ["EnableCrateComponent"]
