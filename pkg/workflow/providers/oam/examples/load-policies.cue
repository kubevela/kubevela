// Load the Application's policies by name, to read a topology policy's settings from a custom step.
import "vela/oam"

policies: oam.#LoadPolicies & {}

if policies.$returns.value != _|_ if policies.$returns.value["eu-clusters"] != _|_ {
	euClusters: policies.$returns.value["eu-clusters"].properties.clusters
}
