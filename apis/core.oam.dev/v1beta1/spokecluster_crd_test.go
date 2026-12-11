/*
Copyright 2026 The KubeVela Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1beta1

import (
	"os"

	. "github.com/onsi/ginkgo/v2"
	"github.com/stretchr/testify/require"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

const spokeClusterCRDPath = "../../../charts/vela-core/crds/core.oam.dev_spokeclusters.yaml"

func loadSpokeClusterCRD(t GinkgoTInterface) *apiextv1.CustomResourceDefinition {
	t.Helper()
	raw, err := os.ReadFile(spokeClusterCRDPath)
	require.NoError(t, err, "generated SpokeCluster CRD must be present in charts/vela-core/crds")
	crd := &apiextv1.CustomResourceDefinition{}
	require.NoError(t, yaml.Unmarshal(raw, crd))
	return crd
}

// v1beta1Schema returns the openAPIV3 schema of the v1beta1 version.
func v1beta1Schema(t GinkgoTInterface, crd *apiextv1.CustomResourceDefinition) *apiextv1.JSONSchemaProps {
	t.Helper()
	for _, v := range crd.Spec.Versions {
		if v.Name == "v1beta1" {
			require.NotNil(t, v.Schema)
			return v.Schema.OpenAPIV3Schema
		}
	}
	t.Fatalf("v1beta1 version not found in CRD")
	return nil
}

// TestSpokeClusterCRD_Namespaced asserts the installed CRD is namespaced
// and named to avoid the Cluster API collision (Requirement 1).
var _ = It("SpokeClusterCRD Namespaced", func() {
	t := GinkgoT()
	r := require.New(t)
	crd := loadSpokeClusterCRD(t)

	r.Equal(apiextv1.NamespaceScoped, crd.Spec.Scope)
	r.Equal("spokeclusters", crd.Spec.Names.Plural)
	r.Equal("SpokeCluster", crd.Spec.Names.Kind)
	r.Equal("core.oam.dev", crd.Spec.Group)

	// Kubectl surface: the spc short name, and the oam category shared by every
	// core.oam.dev CRD so `kubectl get oam` includes SpokeCluster.
	r.Equal([]string{"spc"}, crd.Spec.Names.ShortNames)
	r.Contains(crd.Spec.Names.Categories, "oam")
})

// TestSpokeClusterCRD_PrinterColumns asserts the default and wide fleet-summary
// columns are present (Requirement 5).
var _ = It("SpokeClusterCRD PrinterColumns", func() {
	t := GinkgoT()
	r := require.New(t)
	crd := loadSpokeClusterCRD(t)

	var version *apiextv1.CustomResourceDefinitionVersion
	for i := range crd.Spec.Versions {
		if crd.Spec.Versions[i].Name == "v1beta1" {
			version = &crd.Spec.Versions[i]
		}
	}
	r.NotNil(version)

	var all, defaultCols []string
	paths := map[string]string{}
	for _, c := range version.AdditionalPrinterColumns {
		paths[c.Name] = c.JSONPath
		name := c.Name
		if c.Priority == 0 {
			defaultCols = append(defaultCols, c.Name)
		} else {
			name += "*"
		}
		all = append(all, name)
	}

	// NAME is implicit; AGE is an explicit column here. "*" marks a wide (priority 1)
	// column. The groups: health, what it is, size and load, how the hub reaches it, AGE.
	r.Equal([]string{"STATUS", "CLOUD*", "LATENCY*", "LAST PROBE*", "VERSION", "PLATFORM", "REGION*",
		"READY", "NODES", "CPU%", "CPU*", "MEM%", "MEMORY*", "SYNCED*", "MODE", "AUTH*", "ENDPOINT*", "AGE"}, all)
	r.Equal([]string{"STATUS", "VERSION", "PLATFORM", "READY", "NODES", "CPU%", "MEM%", "MODE", "AGE"}, defaultCols)
	// The used amounts stay in the status for spokes show, but are no column.
	r.NotContains(paths, "CPU USED")
	r.NotContains(paths, "MEM USED")
	r.Equal(".status.clusterInfo.nodes.ready", paths["READY"])
	r.Equal(".status.clusterInfo.nodes.total", paths["NODES"])
	r.Equal(".status.clusterInfo.cpu.usagePercent", paths["CPU%"])
	r.Equal(".status.clusterInfo.memory.usagePercent", paths["MEM%"])
	r.Equal(".status.clusterInfo.cpu.allocatable", paths["CPU"])
	r.Equal(".status.clusterInfo.memory.allocatable", paths["MEMORY"])
	r.Equal(".status.cloud.phase", paths["CLOUD"])
})

// status.cloud is the cloud's view of the control plane, copied from the ClusterGateway
// object (Requirement 15.15).
var _ = It("SpokeClusterCRD Cloud", func() {
	t := GinkgoT()
	r := require.New(t)
	cloud := v1beta1Schema(t, loadSpokeClusterCRD(t)).Properties["status"].Properties["cloud"]
	for _, field := range []string{"phase", "version", "issues", "observedAt"} {
		r.Containsf(cloud.Properties, field, "cloud.%s", field)
	}
	r.Equal("date-time", cloud.Properties["observedAt"].Format)
	issues := cloud.Properties["issues"]
	r.NotNil(issues.MaxItems)
	r.EqualValues(20, *issues.MaxItems)
	for _, field := range []string{"code", "message", "severity"} {
		r.Containsf(issues.Items.Schema.Properties, field, "cloud.issues[].%s", field)
	}
})

// The inventory is read from the spoke: cluster ID, nodes, CPU, memory and pods.
// totalCPU and totalMemory are gone.
var _ = It("SpokeClusterCRD ClusterInfo", func() {
	t := GinkgoT()
	r := require.New(t)
	info := v1beta1Schema(t, loadSpokeClusterCRD(t)).Properties["status"].Properties["clusterInfo"]

	for _, field := range []string{"clusterID", "nodes", "cpu", "memory", "pods", "apiServerEndpoint", "lastSyncedTime"} {
		r.Containsf(info.Properties, field, "clusterInfo.%s", field)
	}
	for _, field := range []string{"nodeCount", "totalCPU", "totalMemory"} {
		r.NotContainsf(info.Properties, field, "clusterInfo.%s must be removed", field)
	}
	nodes := info.Properties["nodes"]
	for _, field := range []string{"total", "ready", "byZone", "byOSArch", "kubeletVersions", "containerRuntimes"} {
		r.Containsf(nodes.Properties, field, "clusterInfo.nodes.%s", field)
	}
	for _, res := range []string{"cpu", "memory"} {
		for _, field := range []string{"capacity", "allocatable", "usage", "usagePercent"} {
			r.Containsf(info.Properties[res].Properties, field, "clusterInfo.%s.%s", res, field)
		}
	}
	r.Contains(info.Properties["pods"].Properties, "running")
	r.Contains(info.Properties["pods"].Properties, "allocatable")
})

// TestSpokeClusterCRD_Enums asserts the closed value sets are enforced at the
// schema level (Requirements 2, 3, 4).
var _ = It("SpokeClusterCRD Enums", func() {
	t := GinkgoT()
	r := require.New(t)
	schema := v1beta1Schema(t, loadSpokeClusterCRD(t))

	enumValues := func(props apiextv1.JSONSchemaProps) []string {
		out := make([]string, 0, len(props.Enum))
		for _, e := range props.Enum {
			// Enum JSON values are quoted strings, e.g. "connect".
			out = append(out, string(e.Raw))
		}
		return out
	}

	spec := schema.Properties["spec"]
	r.ElementsMatch([]string{`"connect"`, `"provision"`, `"adopt"`}, enumValues(spec.Properties["mode"]))
	r.ElementsMatch([]string{`"detach"`, `"orphan"`}, enumValues(spec.Properties["deletionPolicy"]))

	credential := spec.Properties["credential"]
	r.ElementsMatch([]string{`"kubeconfig"`, `"credentialProvider"`}, enumValues(credential.Properties["type"]))
	for _, arm := range []string{"aws", "azure", "gcp", "provider"} {
		r.NotContains(credential.Properties, arm, "the %s arm is removed", arm)
	}

	status := schema.Properties["status"]
	r.ElementsMatch([]string{`"Connected"`, `"Disconnected"`, `"Unknown"`}, enumValues(status.Properties["connection"]))
})

// TestSpokeClusterCRD_OptionalSecretNamespace asserts the kubeconfig Secret
// reference only requires a name; namespace is optional and a different
// namespace is rejected by the admission webhook
// (Requirement 2, criterion 2).
var _ = It("SpokeClusterCRD OptionalSecretNamespace", func() {
	t := GinkgoT()
	r := require.New(t)
	schema := v1beta1Schema(t, loadSpokeClusterCRD(t))

	secretRef := schema.
		Properties["spec"].
		Properties["credential"].
		Properties["kubeconfig"].
		Properties["secretRef"]

	r.Contains(secretRef.Required, "name")
	r.NotContains(secretRef.Required, "namespace")
})

// TestSpokeClusterCRD_RequiredFields asserts credential is the only required
// spec field. mode carries a default, so it is optional (a required field with
// a default is contradictory), and root spec stays optional to match every
// other core.oam.dev CRD.
var _ = It("SpokeClusterCRD RequiredFields", func() {
	t := GinkgoT()
	r := require.New(t)
	schema := v1beta1Schema(t, loadSpokeClusterCRD(t))

	r.NotContains(schema.Required, "spec")

	spec := schema.Properties["spec"]
	r.Contains(spec.Required, "credential")
	r.NotContains(spec.Required, "mode")

	// mode is optional because it defaults to connect (JSON default is a quoted string).
	mode := spec.Properties["mode"]
	r.NotNil(mode.Default)
	r.JSONEq(`"connect"`, string(mode.Default.Raw))
})

// SpokeClusterCRD ProbeTimeoutDefault asserts the schema defaults
// spec.probeTimeoutSeconds to 10, the same value the controller falls back to.
var _ = It("SpokeClusterCRD ProbeTimeoutDefault", func() {
	t := GinkgoT()
	r := require.New(t)
	timeout := v1beta1Schema(t, loadSpokeClusterCRD(t)).Properties["spec"].Properties["probeTimeoutSeconds"]
	r.NotNil(timeout.Default)
	r.JSONEq(`10`, string(timeout.Default.Raw))
})

// TestSpokeClusterCRD_AuthColumnFromSpec asserts the wide AUTH column reads the
// credential type from spec, not a status field (there is no status.authMethod).
var _ = It("SpokeClusterCRD AuthColumnFromSpec", func() {
	t := GinkgoT()
	r := require.New(t)
	crd := loadSpokeClusterCRD(t)

	var version *apiextv1.CustomResourceDefinitionVersion
	for i := range crd.Spec.Versions {
		if crd.Spec.Versions[i].Name == "v1beta1" {
			version = &crd.Spec.Versions[i]
		}
	}
	r.NotNil(version)

	var authPath string
	for _, c := range version.AdditionalPrinterColumns {
		if c.Name == "AUTH" {
			authPath = c.JSONPath
		}
	}
	r.Equal(".spec.credential.type", authPath)
})

// TestSpokeClusterCRD_Phase2Stubs asserts the forward-compatible Phase 2 fields
// are present in the schema with their intended shape. No Phase 1 controller
// reconciles them, but they are published now so the dispatch and rollout work
// in a later phase does not require a breaking CRD change.
var _ = It("SpokeClusterCRD Phase2Stubs", func() {
	t := GinkgoT()
	r := require.New(t)
	schema := v1beta1Schema(t, loadSpokeClusterCRD(t))

	spec := schema.Properties["spec"]
	status := schema.Properties["status"]

	// spec.infraProvisioning.blueprintRef is a name/revision BlueprintReference.
	infra := spec.Properties["infraProvisioning"]
	infraBlueprint := infra.Properties["blueprintRef"]
	r.Contains(infraBlueprint.Properties, "name")
	r.Contains(infraBlueprint.Properties, "revision")
	r.Equal([]string{"name"}, infraBlueprint.Required)

	// status.dispatchedRevision is the revision the dispatch loop compares against
	// spec.blueprintRef.revision.
	r.Contains(status.Properties, "dispatchedRevision")
	r.Equal("string", status.Properties["dispatchedRevision"].Type)

	// status.health summarizes the blueprint health pulled from the spoke.
	health := status.Properties["health"]
	for _, field := range []string{"status", "planesHealthy", "planesTotal", "lastPulledAt"} {
		r.Contains(health.Properties, field)
	}
})

var _ = It("SpokeClusterCRD Phase1CEL", func() {
	t := GinkgoT()
	r := require.New(t)
	schema := v1beta1Schema(t, loadSpokeClusterCRD(t))
	r.GreaterOrEqual(len(schema.XValidations), 3)
	rules := map[string]string{}
	for _, v := range schema.XValidations {
		rules[v.Rule] = v.Message
	}
	r.Contains(rules, "self.metadata.name != 'local'")
	r.Contains(rules, "self.spec.mode == 'connect'")
	r.Contains(rules, "self.spec.mode != 'connect' || !has(self.spec.infraProvisioning)")
})

// The credential union is enforced on the credential schema rather than the root,
// so the error path an operator sees names spec.credential instead of the whole
// object. These are the rules that make a default install (webhook off) reject a
// spec whose arm does not match its type, rather than storing it and reporting
// SpecInvalid from the controller afterwards.
var _ = It("SpokeClusterCRD CredentialUnionCEL", func() {
	t := GinkgoT()
	r := require.New(t)
	schema := v1beta1Schema(t, loadSpokeClusterCRD(t))
	credential := schema.Properties["spec"].Properties["credential"]
	rules := map[string]string{}
	for _, v := range credential.XValidations {
		rules[v.Rule] = v.Message
	}
	r.Len(rules, 2, "one rule per arm, so a mismatch is a single error")
	r.Contains(rules, "self.type != 'kubeconfig' || (has(self.kubeconfig) && !has(self.credentialProvider))")
	r.Contains(rules, "self.type != 'credentialProvider' || (has(self.credentialProvider) && !has(self.kubeconfig))")
	for rule, message := range rules {
		r.NotEmpty(message, "rule %q must carry a message, it is what kubectl apply prints", rule)
	}
})

// The credentialProvider arm is an envelope: a name in the form of a DNS label,
// a free-form config and a list of config sources. The config must keep unknown fields, or the API server
// would prune every field a provider defines and a new cloud would need a CRD
// change.
var _ = It("SpokeClusterCRD ProviderArm", func() {
	t := GinkgoT()
	r := require.New(t)
	schema := v1beta1Schema(t, loadSpokeClusterCRD(t))
	provider, ok := schema.Properties["spec"].Properties["credential"].Properties["credentialProvider"]
	r.True(ok, "spec.credential.credentialProvider must be in the schema")
	r.ElementsMatch([]string{"name"}, provider.Required)
	r.Len(provider.XValidations, 1)
	r.Equal("self.name != 'kubeconfig'", provider.XValidations[0].Rule)

	name := provider.Properties["name"]
	r.Equal("string", name.Type)
	r.Equal(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`, name.Pattern)
	r.NotNil(name.MinLength)
	r.EqualValues(1, *name.MinLength)
	r.NotNil(name.MaxLength)
	r.EqualValues(63, *name.MaxLength)
	r.Empty(name.Enum, "the provider name is free text; there is no fixed list of providers")

	config := provider.Properties["config"]
	r.Equal("object", config.Type)
	r.NotNil(config.XPreserveUnknownFields)
	r.True(*config.XPreserveUnknownFields)
	r.Empty(config.Properties, "the CRD must not name any provider's fields")

	source := provider.Properties["configFrom"].Items.Schema
	r.Len(source.XValidations, 1)
	r.Equal("has(self.configMapRef) != has(self.secretRef)", source.XValidations[0].Rule)
	for _, ref := range []string{"configMapRef", "secretRef"} {
		keyRef := source.Properties[ref]
		r.ElementsMatch([]string{"name"}, keyRef.Required, ref)
		r.NotNil(keyRef.Properties["key"].Default, ref)
		r.Equal(`"config"`, string(keyRef.Properties["key"].Default.Raw), ref)
	}
})
