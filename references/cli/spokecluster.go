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

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/duration"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// Supported values for the -o/--output flag.
const (
	outputTable = "table"
	outputWide  = "wide"
	outputJSON  = "json"
	outputYAML  = "yaml"
	outputName  = "name"

	listOutputFormats = "table, wide, json, yaml, name"
	showOutputFormats = "table, wide, json, yaml"
)

const dash = "-"

// defaultSpokeClusterNamespace is where SpokeClusters normally live; show defaults here.
const defaultSpokeClusterNamespace = "vela-system"

// NewSpokeClusterCommandGroup creates the `vela cluster spokes` command group for
// managing SpokeCluster resources reconciled by vela-cluster-core.
func NewSpokeClusterCommandGroup(c *common.Args) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "spokes",
		Aliases: []string{"spoke", "spokecluster", "spokeclusters"},
		Short:   "Manage SpokeCluster resources (Cluster Connect).",
		Long: "Create, inspect, and detach SpokeCluster resources reconciled by vela-cluster-core. " +
			"Requires the EnableClusterInfrastructure feature gate on vela-cluster-core. " +
			"Prefer this over `vela cluster join` for new clusters.",
		// Override the parent `vela cluster` PersistentPreRunE, which resolves the
		// cluster-gateway service and fails when it is absent. cobra runs only the
		// nearest PersistentPreRunE, so this scopes the override to the spokes group:
		// SpokeCluster commands talk to the hub API server directly and must not
		// depend on cluster-gateway. Requirement 8.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			return nil
		},
	}
	cmd.AddCommand(
		newSpokeClusterListCommand(c),
		newSpokeClusterShowCommand(c),
		newSpokeClusterCreateCommand(c),
		newSpokeClusterDetachCommand(c),
	)
	return cmd
}

// newSpokeClusterListCommand lists SpokeCluster resources in one namespace, or in every
// namespace with -A.
func newSpokeClusterListCommand(c *common.Args) *cobra.Command {
	var namespace, output string
	var allNamespaces bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List SpokeCluster resources.",
		Long: "List SpokeCluster resources in one namespace (vela-system by default), " +
			"or across every namespace with -A.",
		Args: cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			return runSpokeClusterList(ctx, k8sClient, namespace, allNamespaces, cmd.OutOrStdout(), output)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", defaultSpokeClusterNamespace,
		"Namespace to list SpokeClusters from.")
	cmd.Flags().BoolVarP(&allNamespaces, "all-namespaces", "A", false,
		"List SpokeClusters across every namespace. Requires cluster-wide list permission.")
	cmd.Flags().StringVarP(&output, "output", "o", outputTable,
		"Output format. One of: "+listOutputFormats+".")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second,
		"Deadline for the API request.")
	// Silently ignoring one of the two would be worse than refusing both.
	cmd.MarkFlagsMutuallyExclusive("namespace", "all-namespaces")
	return cmd
}

// runSpokeClusterList lists SpokeClusters in namespace, or across every namespace when
// allNamespaces is set, and renders them to out in the requested format. An empty
// namespace with allNamespaces unset falls back to vela-system rather than listing
// cluster-wide, so only the explicit flag widens the scope.
func runSpokeClusterList(ctx context.Context, k8sClient client.Client, namespace string, allNamespaces bool, out io.Writer, output string) error {
	if err := validateFormat(output, listOutputFormats, true); err != nil {
		return err
	}
	var list v1beta1.SpokeClusterList
	var opts []client.ListOption
	if !allNamespaces {
		if namespace == "" {
			namespace = defaultSpokeClusterNamespace
		}
		opts = append(opts, client.InNamespace(namespace))
	}
	if err := k8sClient.List(ctx, &list, opts...); err != nil {
		// A caller with only namespaced rights cannot list cluster-wide, and the
		// apiserver's message never mentions the flag that would work for them.
		if allNamespaces && apierrors.IsForbidden(err) {
			return errors.Wrap(err,
				"failed to list spokeclusters cluster-wide; you may only have namespaced access, so retry with -n <namespace>")
		}
		return spokeClusterAPIError(err, "failed to list spokeclusters")
	}

	switch output {
	case outputJSON, outputYAML:
		return writeObjectAs(k8sClient.Scheme(), &list, output, out)
	default: // table, wide, name
	}
	sort.Slice(list.Items, func(i, j int) bool {
		return list.Items[i].Name < list.Items[j].Name
	})
	if output == outputName {
		for i := range list.Items {
			fmt.Fprintf(out, "spokecluster/%s\n", list.Items[i].Name)
		}
		return nil
	}
	if len(list.Items) == 0 {
		fmt.Fprintln(out, "No SpokeCluster found.")
		return nil
	}
	renderSpokeClusterTable(&list, out, output == outputWide)
	return nil
}

// spokeClusterColumn is one column of the spokes list table. A wide column is printed
// only with -o wide.
type spokeClusterColumn struct {
	header string
	wide   bool
	value  func(sc *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any
}

// spokeClusterColumns follows the order of the SpokeCluster CRD printer columns, after
// NAME and NAMESPACE: the default view is the CRD's default view plus AUTH, and -o wide adds
// the CRD's wide columns in place. AGE is left out, and the used CPU and memory are shown by
// spokes show only.
var spokeClusterColumns = []spokeClusterColumn{
	{header: "NAME", value: func(sc *v1beta1.SpokeCluster, _ *v1beta1.SpokeClusterInfo) any { return sc.Name }},
	{header: "NAMESPACE", value: func(sc *v1beta1.SpokeCluster, _ *v1beta1.SpokeClusterInfo) any { return sc.Namespace }},
	// Health.
	{header: "STATUS", value: func(sc *v1beta1.SpokeCluster, _ *v1beta1.SpokeClusterInfo) any { return connectionString(sc) }},
	{header: "CLOUD", wide: true, value: func(sc *v1beta1.SpokeCluster, _ *v1beta1.SpokeClusterInfo) any { return cloudPhase(sc) }},
	{header: "LATENCY", wide: true, value: func(sc *v1beta1.SpokeCluster, _ *v1beta1.SpokeClusterInfo) any { return latencyField(sc) }},
	{header: "LAST PROBE", wide: true, value: func(sc *v1beta1.SpokeCluster, _ *v1beta1.SpokeClusterInfo) any { return lastProbeAge(sc) }},
	// What it is.
	{header: "VERSION", value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return orDash(ci.KubernetesVersion) }},
	{header: "PLATFORM", value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return orDash(ci.Platform) }},
	{header: "REGION", wide: true, value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return orDash(ci.Region) }},
	// Size and load.
	{header: "READY", value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any {
		return nodeCount(ci.Nodes, func(n *v1beta1.SpokeNodesInfo) int { return n.Ready })
	}},
	{header: "NODES", value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any {
		return nodeCount(ci.Nodes, func(n *v1beta1.SpokeNodesInfo) int { return n.Total })
	}},
	{header: "CPU%", value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return usagePercent(ci.CPU) }},
	{header: "CPU", wide: true, value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return allocatable(ci.CPU) }},
	{header: "MEM%", value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return usagePercent(ci.Memory) }},
	{header: "MEMORY", wide: true, value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return allocatable(ci.Memory) }},
	{header: "SYNCED", wide: true, value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return lastSyncedAge(ci) }},
	// How the hub reaches it.
	{header: "MODE", value: func(sc *v1beta1.SpokeCluster, _ *v1beta1.SpokeClusterInfo) any { return string(sc.Spec.Mode) }},
	{header: "AUTH", value: func(sc *v1beta1.SpokeCluster, _ *v1beta1.SpokeClusterInfo) any { return authField(sc.Spec.Credential) }},
	{header: "ENDPOINT", wide: true, value: func(_ *v1beta1.SpokeCluster, ci *v1beta1.SpokeClusterInfo) any { return orDash(ci.APIServerEndpoint) }},
}

// renderSpokeClusterTable prints the default (and, when wide, extended) table.
func renderSpokeClusterTable(list *v1beta1.SpokeClusterList, out io.Writer, wide bool) {
	var columns []spokeClusterColumn
	for _, c := range spokeClusterColumns {
		if wide || !c.wide {
			columns = append(columns, c)
		}
	}
	headers := make([]any, 0, len(columns))
	for _, c := range columns {
		headers = append(headers, c.header)
	}
	table := newUITable().AddRow(headers...)
	for i := range list.Items {
		sc := &list.Items[i]
		ci := clusterInfo(sc)
		row := make([]any, 0, len(columns))
		for _, c := range columns {
			row = append(row, c.value(sc, ci))
		}
		table.AddRow(row...)
	}
	fmt.Fprintln(out, table.String())
}

// spokeClusterAPIError maps a list/get error to an actionable message. When the API server
// reports no matching kind for SpokeCluster, it says how to install the CRD instead of
// surfacing the raw "no matches for kind" error. Otherwise it wraps err with wrapMsg.
// Requirement 4.
//
// The advice is deliberately about installing the chart, not about the
// EnableClusterInfrastructure feature gate: Helm applies everything under the chart's crds/
// directory unconditionally, so the gate never removes the CRD. A no-match error means the
// chart (or the CRD) was never installed. The gate being off presents differently: the CRD
// resolves and objects can be created, they just never get a status.
func spokeClusterAPIError(err error, wrapMsg string) error {
	if meta.IsNoMatchError(err) {
		return errors.New("the SpokeCluster CRD is not installed; " +
			"install or upgrade the vela-core chart, which ships it under crds/")
	}
	return errors.Wrap(err, wrapMsg)
}

// spokeClusterNotFoundError explains a missing SpokeCluster. The usual cause is a name
// copied out of a listing that spanned namespaces, so it looks the name up cluster-wide
// and names the namespace that actually holds it. The lookup is a courtesy: a caller
// without cluster-wide list gets the plain message rather than an error about a request
// they never made, which is also why this does not simply suggest -A.
func spokeClusterNotFoundError(ctx context.Context, k8sClient client.Client, namespace, name string) error {
	plain := errors.Errorf("SpokeCluster %s/%s not found", namespace, name)

	var list v1beta1.SpokeClusterList
	if err := k8sClient.List(ctx, &list); err != nil {
		return plain
	}
	var elsewhere []string
	for i := range list.Items {
		if list.Items[i].Name == name && list.Items[i].Namespace != namespace {
			elsewhere = append(elsewhere, list.Items[i].Namespace)
		}
	}
	if len(elsewhere) == 0 {
		return plain
	}
	sort.Strings(elsewhere)
	// Names are meant to be unique cluster-wide, so one hit is the normal case and the
	// message can name the flag outright. Several means the webhook was off somewhere.
	if len(elsewhere) == 1 {
		return errors.Errorf("SpokeCluster %q not found in %s, it is in %s; retry with -n %s",
			name, namespace, elsewhere[0], elsewhere[0])
	}
	return errors.Errorf("SpokeCluster %q not found in %s, it is in these namespaces: %s; retry with -n <namespace>",
		name, namespace, strings.Join(elsewhere, ", "))
}

// validateFormat checks output against the supported formats. name is only valid when
// allowName is true (list supports it, show does not). Requirement 7.5.
func validateFormat(output, supported string, allowName bool) error {
	switch output {
	case outputTable, outputWide, outputJSON, outputYAML:
		return nil
	case outputName:
		if allowName {
			return nil
		}
	}
	return errors.Errorf("unsupported output format %q; supported: %s", output, supported)
}

// writeObjectAs marshals a raw API object to out as JSON or YAML, setting its
// GroupVersionKind from the scheme so the output carries apiVersion/kind. Requirement 7.3.
func writeObjectAs(scheme *runtime.Scheme, obj runtime.Object, output string, out io.Writer) error {
	if gvks, _, err := scheme.ObjectKinds(obj); err == nil && len(gvks) > 0 {
		obj.GetObjectKind().SetGroupVersionKind(gvks[0])
	}
	if output == outputYAML {
		data, err := yaml.Marshal(obj)
		if err != nil {
			return errors.Wrap(err, "failed to marshal spokecluster to yaml")
		}
		fmt.Fprint(out, string(data))
		return nil
	}
	data, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return errors.Wrap(err, "failed to marshal spokecluster to json")
	}
	fmt.Fprintln(out, string(data))
	return nil
}

// latencyField renders the last observed hub-to-spoke latency in milliseconds,
// treating zero as not-yet-discovered ("-") rather than a misleading "0ms".
func latencyField(sc *v1beta1.SpokeCluster) string {
	if sc.Status.ClusterInfo == nil || sc.Status.ClusterInfo.LatencyMillis == 0 {
		return dash
	}
	return fmt.Sprintf("%dms", sc.Status.ClusterInfo.LatencyMillis)
}

// conditionAge renders the age since a condition's lastTransitionTime, "-" when unset.
func conditionAge(cond metav1.Condition) string {
	if cond.LastTransitionTime.IsZero() {
		return dash
	}
	return duration.HumanDuration(time.Since(cond.LastTransitionTime.Time))
}

// lastProbeAge renders the age since the last probe, "-" when unset.
func lastProbeAge(sc *v1beta1.SpokeCluster) string {
	if sc.Status.LastProbeTime == nil || sc.Status.LastProbeTime.IsZero() {
		return dash
	}
	return duration.HumanDuration(time.Since(sc.Status.LastProbeTime.Time))
}

// lastSyncedAge renders the age since the inventory was last discovered, "-" when unset.
func lastSyncedAge(ci *v1beta1.SpokeClusterInfo) string {
	if ci.LastSyncedTime == nil || ci.LastSyncedTime.IsZero() {
		return dash
	}
	return duration.HumanDuration(time.Since(ci.LastSyncedTime.Time))
}

// cloudPhase is the CLOUD column: the control plane phase the cloud reports, "-" for a
// kubeconfig spoke or before cluster-gateway has an answer.
func cloudPhase(sc *v1beta1.SpokeCluster) string {
	if sc.Status.Cloud == nil {
		return dash
	}
	return orDash(string(sc.Status.Cloud.Phase))
}

// cloudObservedAge renders how long ago the cloud observed the status, "-" when unknown.
func cloudObservedAge(cloud *v1beta1.SpokeClusterCloudStatus) string {
	if cloud.ObservedAt == nil || cloud.ObservedAt.IsZero() {
		return dash
	}
	return duration.HumanDuration(time.Since(cloud.ObservedAt.Time)) + " ago"
}

// connectionString renders the observed connectivity state, defaulting to Unknown.
func connectionString(sc *v1beta1.SpokeCluster) string {
	if sc.Status.Connection == "" {
		return string(v1beta1.ConnectionStateUnknown)
	}
	return string(sc.Status.Connection)
}

// clusterInfo is status.clusterInfo, or an empty one before discovery, so every field
// renders as "-".
func clusterInfo(sc *v1beta1.SpokeCluster) *v1beta1.SpokeClusterInfo {
	if sc.Status.ClusterInfo == nil {
		return &v1beta1.SpokeClusterInfo{}
	}
	return sc.Status.ClusterInfo
}

// nodeCount renders a node count, "-" until the nodes are discovered. A discovered zero,
// such as no ready node, is shown as 0.
func nodeCount(nodes *v1beta1.SpokeNodesInfo, get func(*v1beta1.SpokeNodesInfo) int) string {
	if nodes == nil {
		return dash
	}
	return strconv.Itoa(get(nodes))
}

// usagePercent renders a resource's usage percent, "-" when no usage is known.
func usagePercent(r *v1beta1.SpokeResourceInfo) string {
	if r == nil || r.UsagePercent == nil {
		return dash
	}
	return strconv.Itoa(*r.UsagePercent)
}

func allocatable(r *v1beta1.SpokeResourceInfo) string {
	if r == nil {
		return dash
	}
	return orDash(r.Allocatable)
}

// resourceSummary renders allocatable, capacity and usage in one line.
func resourceSummary(r *v1beta1.SpokeResourceInfo) string {
	if r == nil {
		return dash
	}
	usage := dash
	if r.Usage != "" {
		usage = r.Usage
		if r.UsagePercent != nil {
			usage += " (" + usagePercent(r) + "%)"
		}
	}
	return fmt.Sprintf("%s allocatable of %s, usage %s", orDash(r.Allocatable), orDash(r.Capacity), usage)
}

// counts renders a count map as key=count pairs sorted by key.
func counts(m map[string]int) string {
	if len(m) == 0 {
		return dash
	}
	pairs := make([]string, 0, len(m))
	for k, v := range m {
		pairs = append(pairs, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(pairs)
	return strings.Join(pairs, ", ")
}

// newSpokeClusterShowCommand shows the detail of a single SpokeCluster resource.
func newSpokeClusterShowCommand(c *common.Args) *cobra.Command {
	var namespace, output string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "show <name>",
		Short: "Show the detail of a SpokeCluster resource.",
		Long:  "Show the spec summary, discovered cluster info, and conditions of a SpokeCluster.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			return runSpokeClusterShow(ctx, k8sClient, namespace, args[0], cmd.OutOrStdout(), output)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", defaultSpokeClusterNamespace,
		"Namespace of the SpokeCluster.")
	cmd.Flags().StringVarP(&output, "output", "o", outputTable,
		"Output format. One of: "+showOutputFormats+".")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second,
		"Deadline for the API request.")
	return cmd
}

// runSpokeClusterShow fetches one SpokeCluster and renders its detail to out in the
// requested format.
func runSpokeClusterShow(ctx context.Context, k8sClient client.Client, namespace, name string, out io.Writer, output string) error {
	if err := validateFormat(output, showOutputFormats, false); err != nil {
		return err
	}
	var sc v1beta1.SpokeCluster
	key := apitypes.NamespacedName{Namespace: namespace, Name: name}
	if err := k8sClient.Get(ctx, key, &sc); err != nil {
		if apierrors.IsNotFound(err) {
			return spokeClusterNotFoundError(ctx, k8sClient, namespace, name)
		}
		return spokeClusterAPIError(err, "failed to get spokecluster")
	}
	if output == outputJSON || output == outputYAML {
		return writeObjectAs(k8sClient.Scheme(), &sc, output, out)
	}
	printSpokeCluster(&sc, out)
	return nil
}

// printSpokeCluster renders the spec summary, an optional Cluster Info block, and an
// optional Conditions table for a single SpokeCluster.
func printSpokeCluster(sc *v1beta1.SpokeCluster, out io.Writer) {
	fmt.Fprintf(out, "Name:       %s\n", sc.Name)
	fmt.Fprintf(out, "Namespace:  %s\n", sc.Namespace)
	fmt.Fprintf(out, "Mode:       %s\n", string(sc.Spec.Mode))
	fmt.Fprintf(out, "Auth:       %s\n", authField(sc.Spec.Credential))
	fmt.Fprintf(out, "Connection: %s\n", connectionString(sc))

	if ci := sc.Status.ClusterInfo; ci != nil {
		fmt.Fprintln(out, "\nCluster Info:")
		fmt.Fprintf(out, "  Cluster ID:         %s\n", orDash(ci.ClusterID))
		fmt.Fprintf(out, "  Kubernetes Version: %s\n", orDash(ci.KubernetesVersion))
		fmt.Fprintf(out, "  Platform:           %s\n", orDash(ci.Platform))
		fmt.Fprintf(out, "  Region:             %s\n", orDash(ci.Region))
		nodes := ci.Nodes
		if nodes == nil {
			nodes = &v1beta1.SpokeNodesInfo{}
			fmt.Fprintf(out, "  Nodes:              %s\n", dash)
		} else {
			fmt.Fprintf(out, "  Nodes:              %d/%d ready\n", nodes.Ready, nodes.Total)
		}
		fmt.Fprintf(out, "  Zones:              %s\n", counts(nodes.ByZone))
		fmt.Fprintf(out, "  OS/Arch:            %s\n", counts(nodes.ByOSArch))
		fmt.Fprintf(out, "  Kubelet:            %s\n", counts(nodes.KubeletVersions))
		fmt.Fprintf(out, "  Runtime:            %s\n", counts(nodes.ContainerRuntimes))
		fmt.Fprintf(out, "  CPU:                %s\n", resourceSummary(ci.CPU))
		fmt.Fprintf(out, "  Memory:             %s\n", resourceSummary(ci.Memory))
		if ci.Pods == nil {
			fmt.Fprintf(out, "  Pods:               %s\n", dash)
		} else {
			fmt.Fprintf(out, "  Pods:               %d running, %d allocatable\n", ci.Pods.Running, ci.Pods.Allocatable)
		}
		fmt.Fprintf(out, "  Endpoint:           %s\n", orDash(ci.APIServerEndpoint))
		fmt.Fprintf(out, "  Latency:            %s\n", latencyField(sc))
		fmt.Fprintf(out, "  Last Synced:        %s\n", lastSyncedAge(ci))
	}

	if cloud := sc.Status.Cloud; cloud != nil {
		fmt.Fprintln(out, "\nCloud:")
		fmt.Fprintf(out, "  Phase:              %s\n", orDash(string(cloud.Phase)))
		fmt.Fprintf(out, "  Version:            %s\n", orDash(cloud.Version))
		fmt.Fprintf(out, "  Observed:           %s\n", cloudObservedAge(cloud))
		if len(cloud.Issues) == 0 {
			fmt.Fprintf(out, "  Issues:             %s\n", dash)
		} else {
			fmt.Fprintln(out, "  Issues:")
			for _, issue := range cloud.Issues {
				fmt.Fprintf(out, "    - %s %s: %s\n", orDash(issue.Severity), orDash(issue.Code), issue.Message)
			}
		}
	}

	if len(sc.Status.Conditions) > 0 {
		fmt.Fprintln(out, "\nConditions:")
		table := newUITable().AddRow("TYPE", "STATUS", "REASON", "MESSAGE", "AGE")
		for _, cond := range sc.Status.Conditions {
			table.AddRow(cond.Type, string(cond.Status), cond.Reason, cond.Message, conditionAge(cond))
		}
		fmt.Fprintln(out, table.String())
	}
}

// authField is the AUTH column: kubeconfig, or provider:<name> for a provider spoke.
func authField(cred v1beta1.CredentialSpec) string {
	if cred.CredentialProvider != nil {
		return "provider:" + cred.CredentialProvider.Name
	}
	return string(cred.Type)
}

const defaultKubeconfigSecretKey = "kubeconfig"

// spokeClusterCreateOpts is the input for runSpokeClusterCreate.
type spokeClusterCreateOpts struct {
	Name           string
	Namespace      string
	KubeconfigPath string
	SecretName     string
	DeletionPolicy v1beta1.SpokeDeletionPolicy
	Provider       string
	Config         []string
	ConfigFile     string
	ConfigFrom     []string
}

// newSpokeClusterCreateCommand creates a SpokeCluster from a kubeconfig file,
// an existing Secret, or a credential provider.
func newSpokeClusterCreateCommand(c *common.Args) *cobra.Command {
	var kubeconfigPath, secretName, deletionPolicy, namespace, provider, configFile string
	var config, configFrom []string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a SpokeCluster from a kubeconfig, an existing Secret, or a credential provider.",
		Long: "Create a SpokeCluster in connect mode. With --kubeconfig, writes a Secret " +
			"unless --secret names an existing one. With --provider, writes no Secret; the named " +
			"credential provider gets the spoke's credential through cluster-gateway on request, " +
			"and the provider's registration schema defines what --config may hold.",
		Example: "# Create from a kubeconfig file (writes Secret <name>-kubeconfig)\n" +
			"> vela cluster spokes create my-spoke --kubeconfig ./spoke.kubeconfig\n" +
			"# Point at an existing Secret in the same namespace\n" +
			"> vela cluster spokes create my-spoke --secret my-kubeconfig\n" +
			"# A credential provider, config given inline (no Secret)\n" +
			"> vela cluster spokes create prod-east --provider aws --config clusterName=prod-east \\\n" +
			"    --config region=us-west-2 --config roleArn=arn:aws:iam::111122223333:role/vela-prod-east \\\n" +
			"    --config externalId=us-west-2/111111111111/hub1/vela-system/credential-provider-aws\n" +
			"# Shared settings from a ConfigMap, the rest from a file\n" +
			"> vela cluster spokes create prod-west --provider aws \\\n" +
			"    --config-from configmap/aws-account-111122223333 --config-file ./prod-west.yaml",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := parseSpokeDeletionPolicy(deletionPolicy)
			if err != nil {
				return err
			}
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			return runSpokeClusterCreate(ctx, k8sClient, cmd.OutOrStdout(), spokeClusterCreateOpts{
				Name:           args[0],
				Namespace:      namespace,
				KubeconfigPath: kubeconfigPath,
				SecretName:     secretName,
				DeletionPolicy: policy,
				Provider:       provider,
				Config:         config,
				ConfigFile:     configFile,
				ConfigFrom:     configFrom,
			})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", defaultSpokeClusterNamespace,
		"Namespace for the SpokeCluster and its credential Secret.")
	cmd.Flags().StringVar(&kubeconfigPath, "kubeconfig", "",
		"Path to a kubeconfig file. Creates a Secret from it unless --secret names an existing one.")
	cmd.Flags().StringVar(&secretName, "secret", "",
		"Existing Secret name, or the name to write when --kubeconfig is also set. Defaults to <name>-kubeconfig.")
	cmd.Flags().StringVar(&provider, "provider", "",
		"Name of the credential provider that resolves the spoke's credential. No Secret is written.")
	cmd.Flags().StringArrayVar(&config, "config", nil,
		"Provider config entry as key=value; the value is a string. Repeatable. Wins over --config-file.")
	cmd.Flags().StringVar(&configFile, "config-file", "",
		"Path to a YAML or JSON object used as the provider config.")
	cmd.Flags().StringArrayVar(&configFrom, "config-from", nil,
		"Shared provider config from configmap/<name>[:key] or secret/<name>[:key] in the SpokeCluster "+
			"namespace (key defaults to config). Repeatable; merged in order, then the inline config.")
	cmd.Flags().StringVar(&deletionPolicy, "deletion-policy", string(v1beta1.SpokeDeletionPolicyDetach),
		"Fate of the gateway registration on delete. One of: detach, orphan.")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second,
		"Deadline for the API request.")
	return cmd
}

func parseSpokeDeletionPolicy(s string) (v1beta1.SpokeDeletionPolicy, error) {
	switch v1beta1.SpokeDeletionPolicy(s) {
	case v1beta1.SpokeDeletionPolicyDetach, v1beta1.SpokeDeletionPolicyOrphan:
		return v1beta1.SpokeDeletionPolicy(s), nil
	default:
		return "", errors.Errorf("invalid --deletion-policy %q (want detach or orphan)", s)
	}
}

// runSpokeClusterCreate writes an optional kubeconfig Secret and a SpokeCluster.
func runSpokeClusterCreate(ctx context.Context, k8sClient client.Client, out io.Writer, opts spokeClusterCreateOpts) error {
	if opts.Namespace == "" {
		opts.Namespace = defaultSpokeClusterNamespace
	}
	if opts.DeletionPolicy == "" {
		opts.DeletionPolicy = v1beta1.SpokeDeletionPolicyDetach
	}

	cred, err := buildCreateCredential(opts)
	if err != nil {
		return err
	}

	var existing v1beta1.SpokeCluster
	err = k8sClient.Get(ctx, apitypes.NamespacedName{Namespace: opts.Namespace, Name: opts.Name}, &existing)
	if err == nil {
		return errors.Errorf("SpokeCluster %s/%s already exists", opts.Namespace, opts.Name)
	}
	if !apierrors.IsNotFound(err) {
		return spokeClusterAPIError(err, "failed to get spokecluster")
	}

	var createdSecret string
	if cred.Type == v1beta1.CredentialTypeKubeconfig {
		secretName, created, err := ensureKubeconfigSecret(ctx, k8sClient, out, opts)
		if err != nil {
			return err
		}
		if created {
			createdSecret = secretName
		}
		cred.Kubeconfig = &v1beta1.KubeconfigCredential{
			SecretRef: v1beta1.SecretKeyRef{Name: secretName},
		}
	}

	sc := &v1beta1.SpokeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: opts.Name, Namespace: opts.Namespace},
		Spec: v1beta1.SpokeClusterSpec{
			Mode:           v1beta1.SpokeClusterModeConnect,
			DeletionPolicy: opts.DeletionPolicy,
			Credential:     cred,
		},
	}
	if err := k8sClient.Create(ctx, sc); err != nil {
		createErr := spokeClusterAPIError(err, "failed to create spokecluster")
		if createdSecret == "" {
			return createErr
		}
		var existing v1beta1.SpokeCluster
		getErr := k8sClient.Get(ctx, apitypes.NamespacedName{Namespace: opts.Namespace, Name: opts.Name}, &existing)
		switch {
		case getErr == nil && (!apierrors.IsAlreadyExists(err) || spokeUsesKubeconfigSecret(&existing, createdSecret)):
			// Timeout after persist, or AlreadyExists from a retried Create of
			// our own object: keep the Secret the SpokeCluster still references.
			return createErr
		case getErr != nil && !apierrors.IsNotFound(getErr):
			return errors.Errorf("%v; could not confirm SpokeCluster %s/%s was absent, Secret %s/%s was left in place: %v",
				createErr, opts.Namespace, opts.Name, opts.Namespace, createdSecret, getErr)
		}
		// Confirmed absent, or AlreadyExists for a different Secret (lost race).
		delErr := k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: createdSecret, Namespace: opts.Namespace,
		}})
		if delErr != nil && !apierrors.IsNotFound(delErr) {
			return errors.Errorf("%v; leftover Secret %s/%s could not be deleted: %v",
				createErr, opts.Namespace, createdSecret, delErr)
		}
		return createErr
	}
	fmt.Fprintf(out, "Created SpokeCluster %s/%s. Watch status with: vela cluster spokes show %s -n %s\n",
		opts.Namespace, opts.Name, opts.Name, opts.Namespace)
	return nil
}

// buildCreateCredential picks the credential arm from create flags.
func buildCreateCredential(opts spokeClusterCreateOpts) (v1beta1.CredentialSpec, error) {
	kubeconfigMode := opts.KubeconfigPath != "" || opts.SecretName != ""
	providerConfigSet := len(opts.Config) > 0 || opts.ConfigFile != "" || len(opts.ConfigFrom) > 0
	switch {
	case opts.Provider != "" && kubeconfigMode:
		return v1beta1.CredentialSpec{}, errors.New("--provider cannot be used with --kubeconfig or --secret")
	case opts.Provider == "" && providerConfigSet:
		return v1beta1.CredentialSpec{}, errors.New("--config, --config-file and --config-from need --provider")
	case opts.Provider == "" && !kubeconfigMode:
		return v1beta1.CredentialSpec{}, errors.New("provide --kubeconfig, --secret, or --provider")
	case opts.Provider == "":
		return v1beta1.CredentialSpec{Type: v1beta1.CredentialTypeKubeconfig}, nil
	}
	config, err := providerConfig(opts.ConfigFile, opts.Config)
	if err != nil {
		return v1beta1.CredentialSpec{}, err
	}
	configFrom, err := parseConfigFrom(opts.ConfigFrom)
	if err != nil {
		return v1beta1.CredentialSpec{}, err
	}
	return v1beta1.CredentialSpec{
		Type: v1beta1.CredentialTypeCredentialProvider,
		CredentialProvider: &v1beta1.CredentialProviderCredential{
			Name:       opts.Provider,
			Config:     config,
			ConfigFrom: configFrom,
		},
	}, nil
}

// providerConfig builds the inline provider config from --config-file, then the
// --config pairs on top. It returns nil when neither is given.
func providerConfig(file string, pairs []string) (*runtime.RawExtension, error) {
	if file == "" && len(pairs) == 0 {
		return nil, nil
	}
	config := map[string]any{}
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, errors.Wrap(err, "failed to read --config-file")
		}
		data, err = yaml.YAMLToJSON(data)
		if err != nil {
			return nil, errors.Wrapf(err, "--config-file %s must hold a YAML or JSON object", file)
		}
		// UseNumber keeps JSON numbers, such as account IDs, exactly as written. A YAML
		// number was already converted by YAMLToJSON above, so quote it in YAML.
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&config); err != nil {
			return nil, errors.Wrapf(err, "--config-file %s must hold a YAML or JSON object", file)
		}
		if config == nil {
			config = map[string]any{}
		}
	}
	for _, pair := range pairs {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || key == "" {
			return nil, errors.Errorf("--config %q: want key=value", pair)
		}
		config[key] = value
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	return &runtime.RawExtension{Raw: raw}, nil
}

// parseConfigFrom turns configmap/<name>[:key] and secret/<name>[:key] into
// configFrom items. An empty key is left for the API server to default.
func parseConfigFrom(refs []string) ([]v1beta1.ConfigSource, error) {
	var sources []v1beta1.ConfigSource
	for _, ref := range refs {
		kind, rest, _ := strings.Cut(ref, "/")
		name, key, _ := strings.Cut(rest, ":")
		keyRef := &v1beta1.ConfigKeyRef{Name: name, Key: key}
		switch {
		case name != "" && kind == "configmap":
			sources = append(sources, v1beta1.ConfigSource{ConfigMapRef: keyRef})
		case name != "" && kind == "secret":
			sources = append(sources, v1beta1.ConfigSource{SecretRef: keyRef})
		default:
			return nil, errors.Errorf("--config-from %q: want configmap/<name>[:key] or secret/<name>[:key]", ref)
		}
	}
	return sources, nil
}

// spokeUsesKubeconfigSecret reports whether sc's kubeconfig credential names secretName.
func spokeUsesKubeconfigSecret(sc *v1beta1.SpokeCluster, secretName string) bool {
	if sc == nil {
		return false
	}
	kc := sc.Spec.Credential.Kubeconfig
	return sc.Spec.Credential.Type == v1beta1.CredentialTypeKubeconfig && kc != nil && kc.SecretRef.Name == secretName
}

// ensureKubeconfigSecret creates a Secret from --kubeconfig, or checks --secret exists.
// created is true only when this call wrote a new Secret, so the caller can
// delete it if the SpokeCluster create is then rejected.
func ensureKubeconfigSecret(ctx context.Context, k8sClient client.Client, out io.Writer, opts spokeClusterCreateOpts) (string, bool, error) {
	secretName := opts.SecretName
	if opts.KubeconfigPath != "" {
		if secretName == "" {
			secretName = opts.Name + "-kubeconfig"
		}
		data, err := os.ReadFile(opts.KubeconfigPath)
		if err != nil {
			return "", false, errors.Wrap(err, "failed to read kubeconfig")
		}
		if len(data) == 0 {
			return "", false, errors.New("kubeconfig file is empty")
		}
		var secret corev1.Secret
		err = k8sClient.Get(ctx, apitypes.NamespacedName{Namespace: opts.Namespace, Name: secretName}, &secret)
		if err == nil {
			return "", false, errors.Errorf("Secret %s/%s already exists; pass --secret %s without --kubeconfig to reuse it",
				opts.Namespace, secretName, secretName)
		}
		if !apierrors.IsNotFound(err) {
			return "", false, errors.Wrap(err, "failed to get secret")
		}
		secret = corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: opts.Namespace},
			Type:       corev1.SecretTypeOpaque,
			Data:       map[string][]byte{defaultKubeconfigSecretKey: data},
		}
		if err := k8sClient.Create(ctx, &secret); err != nil {
			return "", false, errors.Wrap(err, "failed to create kubeconfig secret")
		}
		fmt.Fprintf(out, "Created Secret %s/%s.\n", opts.Namespace, secretName)
		return secretName, true, nil
	}
	var secret corev1.Secret
	err := k8sClient.Get(ctx, apitypes.NamespacedName{Namespace: opts.Namespace, Name: secretName}, &secret)
	if apierrors.IsNotFound(err) {
		return "", false, errors.Errorf("Secret %s/%s not found", opts.Namespace, secretName)
	}
	if err != nil {
		return "", false, errors.Wrap(err, "failed to get secret")
	}
	return secretName, false, nil
}

// newSpokeClusterDetachCommand deletes a SpokeCluster. The controller then
// detaches or orphans the gateway registration per deletionPolicy.
func newSpokeClusterDetachCommand(c *common.Args) *cobra.Command {
	var namespace string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "detach <name>",
		Short: "Delete a SpokeCluster (controller detaches or orphans the registration).",
		Long: "Delete the SpokeCluster resource. The controller removes the gateway Secret " +
			"when deletionPolicy is detach (the default), or leaves it when orphan. " +
			"The source kubeconfig Secret is left in place.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			return runSpokeClusterDetach(ctx, k8sClient, namespace, args[0], cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", defaultSpokeClusterNamespace,
		"Namespace of the SpokeCluster.")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second,
		"Deadline for the API request.")
	return cmd
}

// runSpokeClusterDetach deletes one SpokeCluster. The source Secret is not deleted.
func runSpokeClusterDetach(ctx context.Context, k8sClient client.Client, namespace, name string, out io.Writer) error {
	if namespace == "" {
		namespace = defaultSpokeClusterNamespace
	}
	var sc v1beta1.SpokeCluster
	if err := k8sClient.Get(ctx, apitypes.NamespacedName{Namespace: namespace, Name: name}, &sc); err != nil {
		if apierrors.IsNotFound(err) {
			return spokeClusterNotFoundError(ctx, k8sClient, namespace, name)
		}
		return spokeClusterAPIError(err, "failed to get spokecluster")
	}
	if err := k8sClient.Delete(ctx, &sc); err != nil {
		return errors.Wrap(err, "failed to delete spokecluster")
	}
	policy := sc.Spec.DeletionPolicy
	if policy == "" {
		policy = v1beta1.SpokeDeletionPolicyDetach
	}
	msg := fmt.Sprintf("Deleted SpokeCluster %s/%s (deletionPolicy=%s).", namespace, name, policy)
	if sc.Spec.Credential.Type == v1beta1.CredentialTypeKubeconfig {
		msg += " Source Secret is left in place."
	}
	fmt.Fprintln(out, msg)
	return nil
}
