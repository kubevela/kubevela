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

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	querytypes "github.com/oam-dev/kubevela/pkg/utils/types"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/query"
)

const secretKind = "Secret"

// GetManagedResourceInput selects resources an Application manages. With
// only the application set it returns the whole tree; kind and name narrow
// it to one object and include its live content.
type GetManagedResourceInput struct {
	ApplicationRef
	Component string `json:"component,omitempty" jsonschema:"Only resources created by this component."`
	Cluster   string `json:"cluster,omitempty" jsonschema:"Only resources in this cluster. Use local for the control plane."`
	Kind      string `json:"kind,omitempty" jsonschema:"Only resources of this kind, for example Deployment."`
	// ResourceName is distinct from Name, which the embedded ApplicationRef
	// owns; a same-named field would shadow it and drop it from the schema.
	ResourceName string `json:"resourceName,omitempty" jsonschema:"Only the resource with this name. With kind this selects one object and returns its live content."`
}

// ResourceHealth is the health the resource tree computed for one object.
type ResourceHealth struct {
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
	// Derived is set when the status was computed from the object's pods.
	Derived bool `json:"derived,omitempty" jsonschema:"True when this status was computed from the object's pods, because its own health check reported Healthy while some of its pods were not."`
}

// deriveFromPods corrects a managed object whose own health check reports
// Healthy while pods under it are failing. The resource tree reads most
// workload kinds with kstatus, which judges a Deployment by its replica
// counts and conditions, so a rolled-out Deployment whose pods crash-loop
// still reads as healthy at the top line. All pods failing is UnHealthy;
// some failing is Progressing. The original verdict is kept in the message.
// Jobs and CronJobs are judged only by pods that failed outright: their pods
// run to completion, so a running pod reads as Progressing and a retried one
// as failed while the Job is fine. A started Job without a Failed condition
// reads as healthy, so one whose every pod failed is UnHealthy here.
func deriveFromPods(nodes []ResourceNode) []ResourceNode {
	if len(nodes) == 0 || nodes[0].Health.Status != string(querytypes.HealthStatusHealthy) {
		return nodes
	}
	batch := nodes[0].Kind == "Job" || nodes[0].Kind == "CronJob"
	pods, failing := 0, 0
	for _, n := range nodes[1:] {
		if n.Kind != podKind {
			continue
		}
		pods++
		switch {
		case batch && n.Health.Status == string(querytypes.HealthStatusUnHealthy):
			failing++
		case !batch && n.Health.Status != string(querytypes.HealthStatusHealthy):
			failing++
		}
	}
	if failing == 0 || (batch && failing < pods) {
		return nodes
	}
	status := string(querytypes.HealthStatusProgressing)
	if failing == pods {
		status = string(querytypes.HealthStatusUnHealthy)
	}
	nodes[0].Health = ResourceHealth{
		Status:  status,
		Reason:  fmt.Sprintf("%d of %d pods are not healthy", failing, pods),
		Message: "the object's own health check reported Healthy",
		Derived: true,
	}
	return nodes
}

// ResourceNode is one object in a managed resource's tree. The tree is
// returned flat in depth-first order: Depth is 0 for the managed object
// and Parent names the node above, so the shape survives a schema that
// cannot express recursion.
type ResourceNode struct {
	Depth      int            `json:"depth"`
	Parent     string         `json:"parent,omitempty"`
	Cluster    string         `json:"cluster"`
	APIVersion string         `json:"apiVersion,omitempty"`
	Kind       string         `json:"kind"`
	Namespace  string         `json:"namespace,omitempty"`
	Name       string         `json:"name"`
	Health     ResourceHealth `json:"health"`
	Info       map[string]any `json:"info,omitempty"`
	CreatedAt  *time.Time     `json:"createdAt,omitempty"`
	Deleting   bool           `json:"deleting,omitempty"`
}

// ManagedResource is one object a ResourceTracker records, with its live
// tree and, when it was selected alone, its live content.
type ManagedResource struct {
	Cluster    string `json:"cluster"`
	Component  string `json:"component"`
	Trait      string `json:"trait,omitempty"`
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	// Latest is false for resources only an outdated revision still holds.
	Latest   bool   `json:"latest"`
	Revision string `json:"revision,omitempty"`
	// Tree is the managed object and everything it owns, depth-first.
	Tree []ResourceNode `json:"tree,omitempty"`
	// Object is the live object without managedFields. It is present only
	// when the input selected exactly one resource. Secrets return metadata
	// only.
	Object map[string]any `json:"object,omitempty"`
	// ObjectNote says why Object is absent or reduced.
	ObjectNote string `json:"objectNote,omitempty"`
}

// GetManagedResourceOutput is the structured result of get_managed_resource.
type GetManagedResourceOutput struct {
	Application string            `json:"application"`
	Namespace   string            `json:"namespace"`
	Resources   []ManagedResource `json:"resources" jsonschema:"Managed objects with cluster, health and the live resource tree. A single match also carries the live object."`
	Evidence    []string          `json:"evidence"`
	Meta        Meta              `json:"meta"`
}

func (d *deps) getManagedResource(ctx context.Context, _ *sdk.CallToolRequest, in GetManagedResourceInput) (*sdk.CallToolResult, GetManagedResourceOutput, error) {
	out := GetManagedResourceOutput{Resources: []ManagedResource{}}
	app, err := d.loadApplication(ctx, in.ApplicationRef)
	if err != nil {
		return nil, out, err
	}
	out.Application, out.Namespace = app.Name, app.Namespace
	out.Evidence = []string{applicationEvidence(app)}

	applied, info, err := d.listAppliedResources(ctx, app, in.Component, in.Cluster)
	if err != nil {
		return nil, out, err
	}
	clusters := map[string]bool{}
	for i := range applied {
		clusters[applied[i].Cluster] = true
		res := applied[i]
		if in.Kind != "" && !strings.EqualFold(res.Kind, in.Kind) {
			continue
		}
		if in.ResourceName != "" && res.Name != in.ResourceName {
			continue
		}
		out.Resources = append(out.Resources, viewManagedResource(res))
	}
	if in.ResourceName != "" && len(out.Resources) == 0 {
		for _, r := range info.unread {
			if r.Name == in.ResourceName && (in.Kind == "" || strings.EqualFold(r.Kind, in.Kind)) {
				return nil, out, fmt.Errorf("%s %s in cluster %s is recorded by application %s/%s but could not be read: this server may not be allowed to read it, or it was deleted after it was recorded", r.Kind, objectName(r.Namespace, r.Name), clusterName(r.Cluster), app.Namespace, app.Name)
			}
		}
		return nil, out, fmt.Errorf("%s %q is not managed by application %s/%s; only managed objects are read", kindLabel(in.Kind), in.ResourceName, app.Namespace, app.Name)
	}
	out.Meta = d.meta(ctx)
	out.Meta.Warnings = append(out.Meta.Warnings, withheldWarning(info.withheld)...)
	out.Meta.Warnings = append(out.Meta.Warnings, info.notes...)
	if len(info.untraced) > 0 {
		out.Meta.Truncated = true
	}
	if w := d.remoteReadWarning(ctx, clusters); w != "" {
		out.Meta.Warnings = append(out.Meta.Warnings, w)
	}
	for i := range out.Resources {
		if len(out.Resources[i].Tree) > maxTreeNodes {
			out.Resources[i].Tree = out.Resources[i].Tree[:maxTreeNodes]
			out.Meta.Truncated = true
			out.Meta.Warnings = append(out.Meta.Warnings, fmt.Sprintf("%s %s has more than %d objects in its tree; only the first %d are listed", out.Resources[i].Kind, out.Resources[i].Name, maxTreeNodes, maxTreeNodes))
		}
	}
	if len(out.Resources) == 1 && (in.ResourceName != "" || in.Kind != "") {
		d.attachLiveObject(ctx, &out.Resources[0], &out)
	}
	return nil, out, nil
}

// withheldWarning explains resources dropped by the namespace allowlist.
func withheldWarning(withheld int) []string {
	if withheld == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%d managed resources are outside this server's allowed namespaces and were withheld", withheld)}
}

// appliedInfo is what listAppliedResources knows beyond the resources
// themselves: how many it withheld, notes for the caller to surface, which
// resources it listed without tracing their tree, and which recorded
// resources the tree pass could not read.
type appliedInfo struct {
	withheld int
	notes    []string
	untraced map[string]bool
	// unread are resources the trackers record that the tree pass did not
	// return, so they are absent from the resources listed.
	unread []querytypes.AppliedResource
}

// appliedKey identifies a managed resource for appliedInfo.untraced.
func appliedKey(r querytypes.AppliedResource) string {
	return clusterName(r.Cluster) + "/" + r.Namespace + "/" + r.Kind + "/" + r.Name
}

// listAppliedResources runs the same collector VelaQL's resource views use,
// so the tree and health here match vela status --tree. When the server
// has a namespace allowlist, resources recorded in other namespaces are
// dropped before anything is read from them and the count is returned:
// an Application can record objects anywhere a topology or read-only
// policy points, and the allowlist must hold for those too. Cluster-scoped
// objects have no namespace and are withheld under an allowlist.
func (d *deps) listAppliedResources(ctx context.Context, app *v1beta1.Application, component, cluster string) ([]querytypes.AppliedResource, appliedInfo, error) {
	if d.f.Client() == nil {
		return nil, appliedInfo{}, errNoConfig
	}
	// The tree pass reads every recorded root, a Secret included; this
	// client turns that read into a metadata-only one.
	cli := secretMetadataClient{d.f.Client()}
	opt := query.Option{
		Name:      app.Name,
		Namespace: app.Namespace,
		WithTree:  true,
		Filter:    query.FilterOption{Cluster: cluster},
	}
	if component != "" {
		opt.Filter.Components = []string{component}
	}
	if len(d.opts.Namespaces) > 0 {
		// Without a tree the collector only reads ResourceTrackers, so the
		// allowlist can be applied before any object in a foreign namespace
		// is touched; the tree is then built for the survivors only.
		opt.WithTree = false
		recorded, err := query.NewAppCollector(cli, opt).ListApplicationResources(ctx, app)
		if err != nil {
			return nil, appliedInfo{}, fmt.Errorf("list managed resources of %s/%s: %w", app.Namespace, app.Name, err)
		}
		withheld := 0
		allowed := []querytypes.AppliedResource{}
		for i := range recorded {
			if recorded[i].Namespace == "" || d.namespaceAllowed(recorded[i].Namespace) != nil {
				withheld++
				continue
			}
			allowed = append(allowed, recorded[i])
		}
		if len(allowed) == 0 {
			return allowed, appliedInfo{withheld: withheld}, nil
		}
		// One tree pass per allowed cluster and namespace: the collector's
		// filter then skips every other recorded object before reading it.
		type scope struct{ cluster, namespace string }
		var scopes []scope
		seen := map[scope]bool{}
		for _, r := range allowed {
			sc := scope{r.Cluster, r.Namespace}
			if sc.cluster == "" {
				sc.cluster = localCluster
			}
			if !seen[sc] {
				seen[sc] = true
				scopes = append(scopes, sc)
			}
		}
		// Each scope is a collector pass, so they are bounded. Resources in
		// scopes past the bound are listed without a tree and reported.
		var kept []querytypes.AppliedResource
		info := appliedInfo{withheld: withheld, untraced: map[string]bool{}}
		if len(scopes) > maxTreeScopes {
			skipped := map[scope]bool{}
			for _, sc := range scopes[maxTreeScopes:] {
				skipped[sc] = true
			}
			for _, r := range allowed {
				sc := scope{r.Cluster, r.Namespace}
				if sc.cluster == "" {
					sc.cluster = localCluster
				}
				if skipped[sc] {
					kept = append(kept, r)
					info.untraced[appliedKey(r)] = true
				}
			}
			info.notes = append(info.notes, fmt.Sprintf("the Application spans %d cluster and namespace pairs; this server traces resource trees in the first %d, so %d resources in further pairs are listed but not traced. Narrow by cluster or component to trace them", len(scopes), maxTreeScopes, len(kept)))
			scopes = scopes[:maxTreeScopes]
		}
		// The roots are allowed, but tree rules follow children by label
		// (a Flux HelmRelease or Kustomization lists cluster-wide), so every
		// read below them is held to the allowlist too.
		allowedNS := func(ns string) bool { return ns != "" && d.namespaceAllowed(ns) == nil }
		treeCli := &allowlistTreeClient{Client: cli, allowed: allowedNS, namespaces: d.opts.Namespaces}
		for _, sc := range scopes {
			o := opt
			o.WithTree = true
			o.Filter.Cluster, o.Filter.ClusterNamespace = sc.cluster, sc.namespace
			applied, err := query.NewAppCollector(treeCli, o).ListApplicationResources(ctx, app)
			if err != nil {
				return nil, info, fmt.Errorf("list managed resources of %s/%s: %w", app.Namespace, app.Name, err)
			}
			kept = append(kept, applied...)
		}
		if dropped := pruneTrees(kept, allowedNS); dropped > 0 || treeCli.refusedCount() > 0 {
			info.notes = append(info.notes, fmt.Sprintf("objects under the managed resources that live outside this server's allowed namespaces, or at cluster scope, were not read or are not shown (%d reads refused, %d tree nodes withheld)", treeCli.refusedCount(), dropped))
		}
		info.notes = append(info.notes, unreadResources(allowed, kept)...)
		info.unread = missingResources(allowed, kept)
		return kept, info, nil
	}
	// The trackers say what the Application manages; the tree pass skips any
	// object it fails to read, so the two are compared to report what is missing.
	recordedOpt := opt
	recordedOpt.WithTree = false
	recorded, err := query.NewAppCollector(cli, recordedOpt).ListApplicationResources(ctx, app)
	if err != nil {
		return nil, appliedInfo{}, fmt.Errorf("list managed resources of %s/%s: %w", app.Namespace, app.Name, err)
	}
	applied, err := query.NewAppCollector(cli, opt).ListApplicationResources(ctx, app)
	if err != nil {
		return nil, appliedInfo{}, fmt.Errorf("list managed resources of %s/%s: %w", app.Namespace, app.Name, err)
	}
	return applied, appliedInfo{notes: unreadResources(recorded, applied), unread: missingResources(recorded, applied)}, nil
}

// secretMetadataClient serves Secret reads through the metadata-only API: a
// Get of an unstructured Secret and a List of Secrets, unstructured or
// typed. The collector's tree pass therefore gets a Secret's metadata,
// enough for its tree node and health, and never its data or type. Every
// other read passes through unchanged.
type secretMetadataClient struct{ client.Client }

func (c secretMetadataClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return c.Client.Get(ctx, key, obj, opts...)
	}
	gvk := u.GroupVersionKind()
	if gvk.Group != "" || gvk.Kind != secretKind {
		return c.Client.Get(ctx, key, obj, opts...)
	}
	pm := &metav1.PartialObjectMetadata{}
	pm.SetGroupVersionKind(gvk)
	if err := c.Client.Get(ctx, key, pm, opts...); err != nil {
		return err
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pm)
	if err != nil {
		return err
	}
	u.Object = raw
	u.SetGroupVersionKind(gvk)
	return nil
}

// List serves a list of core Secrets, unstructured or typed, from the
// metadata-only API. The tree pass lists Secrets as children of some kinds,
// such as a Flux HelmRelease. Each item comes back with its metadata only.
func (c secretMetadataClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	switch l := list.(type) {
	case *unstructured.UnstructuredList:
		gvk := l.GroupVersionKind()
		if gvk.Group != "" || (gvk.Kind != secretKind+"List" && gvk.Kind != secretKind) {
			return c.Client.List(ctx, list, opts...)
		}
		pml, err := c.listSecretMetadata(ctx, opts...)
		if err != nil {
			return err
		}
		items := make([]unstructured.Unstructured, 0, len(pml.Items))
		for i := range pml.Items {
			raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&pml.Items[i])
			if err != nil {
				return err
			}
			item := unstructured.Unstructured{Object: raw}
			item.SetAPIVersion(corev1.SchemeGroupVersion.String())
			item.SetKind(secretKind)
			items = append(items, item)
		}
		l.Items = items
		l.SetResourceVersion(pml.ResourceVersion)
		l.SetContinue(pml.Continue)
		l.SetRemainingItemCount(pml.RemainingItemCount)
		return nil
	case *corev1.SecretList:
		pml, err := c.listSecretMetadata(ctx, opts...)
		if err != nil {
			return err
		}
		l.ListMeta = pml.ListMeta
		l.Items = make([]corev1.Secret, len(pml.Items))
		for i := range pml.Items {
			l.Items[i] = corev1.Secret{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: secretKind}, ObjectMeta: pml.Items[i].ObjectMeta}
		}
		return nil
	}
	return c.Client.List(ctx, list, opts...)
}

// listSecretMetadata lists core v1 Secrets through the metadata-only API.
func (c secretMetadataClient) listSecretMetadata(ctx context.Context, opts ...client.ListOption) (*metav1.PartialObjectMetadataList, error) {
	pml := &metav1.PartialObjectMetadataList{}
	pml.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind(secretKind + "List"))
	if err := c.Client.List(ctx, pml, opts...); err != nil {
		return nil, err
	}
	return pml, nil
}

// maxUnreadListed bounds how many unread resources a note names.
const maxUnreadListed = 10

// unreadResources names the resources the trackers record that the tree pass
// did not return. The collector skips an object it cannot read, or that was
// deleted since it was recorded, and only logs it; without this note the
// answer would look complete while lacking those objects' pods and endpoints.
func unreadResources(recorded, read []querytypes.AppliedResource) []string {
	got := make(map[string]bool, len(read))
	for i := range read {
		got[appliedKey(read[i])] = true
	}
	seen := map[string]bool{}
	var missing []string
	for i := range recorded {
		k := appliedKey(recorded[i])
		if got[k] || seen[k] {
			continue
		}
		seen[k] = true
		missing = append(missing, recorded[i].Kind+" "+objectName(recorded[i].Namespace, recorded[i].Name)+" in cluster "+clusterName(recorded[i].Cluster))
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	listed := missing
	more := ""
	if len(listed) > maxUnreadListed {
		listed, more = listed[:maxUnreadListed], fmt.Sprintf(" and %d more", len(missing)-maxUnreadListed)
	}
	return []string{fmt.Sprintf("%d managed resources could not be read, or were deleted after they were recorded, so they and the pods and endpoints under them are missing from this answer: %s%s",
		len(missing), strings.Join(listed, ", "), more)}
}

// missingResources returns the resources in recorded that read does not
// contain, once each, for callers that must not mistake them for absent.
func missingResources(recorded, read []querytypes.AppliedResource) []querytypes.AppliedResource {
	got := make(map[string]bool, len(read))
	for i := range read {
		got[appliedKey(read[i])] = true
	}
	var missing []querytypes.AppliedResource
	for i := range recorded {
		k := appliedKey(recorded[i])
		if !got[k] {
			got[k] = true
			missing = append(missing, recorded[i])
		}
	}
	return missing
}

// attachLiveObject reads the selected object from its cluster. A Secret is
// read as metadata only, so its data never reaches this process.
func (d *deps) attachLiveObject(ctx context.Context, res *ManagedResource, out *GetManagedResourceOutput) {
	key := client.ObjectKey{Namespace: res.Namespace, Name: res.Name}
	cctx := ctx
	if res.Cluster != "" && res.Cluster != localCluster {
		cctx = multicluster.ContextWithClusterName(ctx, res.Cluster)
	}
	if res.Kind == secretKind {
		d.attachSecretMetadata(cctx, key, res, out)
		return
	}
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(res.APIVersion)
	obj.SetKind(res.Kind)
	if err := d.f.Client().Get(cctx, key, obj); err != nil {
		res.ObjectNote = "live read failed: " + redactLine(err.Error())
		return
	}
	out.Evidence = append(out.Evidence, fmt.Sprintf("%s %s/%s in cluster %s resourceVersion %s", res.Kind, res.Namespace, res.Name, res.Cluster, obj.GetResourceVersion()))
	content := redactObject(obj.DeepCopy().Object)
	if res.Kind == "ConfigMap" {
		res.ObjectNote = "ConfigMap values are not returned, only their keys; read values through the Kubernetes MCP under its own policy"
	}
	if size := jsonSize(content); size > maxObjectBytes {
		res.ObjectNote = fmt.Sprintf("live object is %d bytes, over the %d byte limit; read it with the Kubernetes MCP or kubectl", size, maxObjectBytes)
		out.Meta.Truncated = true
		return
	}
	res.Object = content
}

// jsonSize is the encoded size of v, or 0 when it cannot be encoded.
func jsonSize(v any) int {
	raw, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(raw)
}

func viewManagedResource(res querytypes.AppliedResource) ManagedResource {
	m := ManagedResource{
		Cluster:    clusterName(res.Cluster),
		Component:  res.Component,
		Trait:      res.Trait,
		APIVersion: res.APIVersion,
		Kind:       res.Kind,
		Namespace:  res.Namespace,
		Name:       res.Name,
		Latest:     res.Latest,
		Revision:   res.Revision,
	}
	if res.ResourceTree != nil {
		m.Tree = deriveFromPods(flattenTree(res.ResourceTree, 0, "", nil))
	}
	return m
}

// attachSecretMetadata reads a Secret through the metadata-only API, so
// the request itself never returns data or type. The Factory's client is an
// uncached controller-runtime client, which routes PartialObjectMetadata to
// its metadata client; that client asks the API server for
// "as=PartialObjectMetadata", so the response carries no Secret data.
func (d *deps) attachSecretMetadata(ctx context.Context, key client.ObjectKey, res *ManagedResource, out *GetManagedResourceOutput) {
	pm := &metav1.PartialObjectMetadata{}
	pm.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind(secretKind))
	if err := d.f.Client().Get(ctx, key, pm); err != nil {
		res.ObjectNote = "live read failed: " + redactLine(err.Error())
		return
	}
	out.Evidence = append(out.Evidence, fmt.Sprintf("%s %s/%s in cluster %s resourceVersion %s, metadata only", res.Kind, res.Namespace, res.Name, res.Cluster, pm.GetResourceVersion()))
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pm)
	if err != nil {
		res.ObjectNote = "Secret metadata could not be read: " + redactLine(err.Error())
		return
	}
	meta := redactObject(map[string]any{"apiVersion": "v1", "kind": secretKind, "metadata": raw["metadata"]})
	if size := jsonSize(meta); size > maxObjectBytes {
		res.ObjectNote = fmt.Sprintf("Secret metadata is %d bytes, over the %d byte limit; content is never returned", size, maxObjectBytes)
		out.Meta.Truncated = true
		return
	}
	res.Object = meta
	res.ObjectNote = "Secret content is never read or returned; metadata only"
}

// flattenTree appends n and its descendants depth-first.
func flattenTree(n *querytypes.ResourceTreeNode, depth int, parent string, out []ResourceNode) []ResourceNode {
	if n == nil {
		return out
	}
	node := viewResourceNode(n, depth, parent)
	out = append(out, node)
	self := node.Kind + "/" + node.Name
	for _, leaf := range n.LeafNodes {
		out = flattenTree(leaf, depth+1, self, out)
	}
	return out
}

func viewResourceNode(n *querytypes.ResourceTreeNode, depth int, parent string) ResourceNode {
	node := ResourceNode{
		Depth:      depth,
		Parent:     parent,
		Cluster:    clusterName(n.Cluster),
		APIVersion: n.APIVersion,
		Kind:       n.Kind,
		Namespace:  n.Namespace,
		Name:       n.Name,
		Health: ResourceHealth{
			Status:  string(n.HealthStatus.Status),
			Reason:  text(n.HealthStatus.Reason),
			Message: text(n.HealthStatus.Message),
		},
		CreatedAt: timePtr(n.CreationTimestamp),
		Deleting:  !n.DeletionTimestamp.IsZero(),
	}
	if len(n.AdditionalInfo) > 0 {
		node.Info, _ = redactMap(n.AdditionalInfo).(map[string]any)
	}
	return node
}

func kindLabel(kind string) string {
	if kind == "" {
		return "resource"
	}
	return kind
}

// allowlistTreeClient holds the tree pass to a namespace allowlist. A Get or
// List in a namespace that is not allowed, or of a cluster-scoped object, is
// refused with errOutsideAllowlist, as a Forbidden error, which the collector
// skips like any read it cannot make. A List across all namespaces, which tree rules such as the
// Flux ones send, becomes one List per allowed namespace.
type allowlistTreeClient struct {
	client.Client
	allowed    func(string) bool
	namespaces []string

	mu      sync.Mutex
	refused int
}

func (c *allowlistTreeClient) refuse() error {
	c.mu.Lock()
	c.refused++
	c.mu.Unlock()
	// Forbidden, like a read the user's own RBAC refuses: the tree walker
	// leaves such a child out and keeps its parent.
	return kerrors.NewForbidden(schema.GroupResource{}, "", errOutsideAllowlist)
}

func (c *allowlistTreeClient) refusedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused
}

// namespacedList reports whether a list's items are namespaced. A REST
// mapper knows the item kind, not the list kind, so the List suffix is
// dropped first. A kind the mapper cannot place counts as cluster-scoped.
func (c *allowlistTreeClient) namespacedList(list client.ObjectList) bool {
	gvk, err := c.Client.GroupVersionKindFor(list)
	if err != nil {
		return false
	}
	gvk.Kind = strings.TrimSuffix(gvk.Kind, "List")
	namespaced, err := c.Client.IsObjectNamespaced(gvkObject(gvk))
	return err == nil && namespaced
}

// gvkObject is an empty object of the given kind, for scope lookups.
func gvkObject(gvk schema.GroupVersionKind) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	return u
}

// trackerKind reports a read of KubeVela's ResourceTrackers. They are
// cluster-scoped and say what the Application manages; the allowlist is
// applied to what they record, so they are read whatever the allowlist.
func (c *allowlistTreeClient) trackerKind(obj runtime.Object) bool {
	gvk, err := c.Client.GroupVersionKindFor(obj)
	if err != nil {
		return false
	}
	return gvk.Group == v1beta1.Group && strings.TrimSuffix(gvk.Kind, "List") == v1beta1.ResourceTrackerKind
}

func (c *allowlistTreeClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if !c.allowed(key.Namespace) && !c.trackerKind(obj) {
		return c.refuse()
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *allowlistTreeClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	o := &client.ListOptions{}
	o.ApplyOptions(opts)
	if c.trackerKind(list) || (treeRules(o) && isConfigMapList(list)) {
		return c.Client.List(ctx, list, opts...)
	}
	if o.Namespace == "" && !c.namespacedList(list) {
		return c.refuse()
	}
	if o.Namespace != "" {
		if !c.allowed(o.Namespace) {
			return c.refuse()
		}
		return c.Client.List(ctx, list, opts...)
	}
	var items []runtime.Object
	for _, ns := range c.namespaces {
		if !c.allowed(ns) {
			continue
		}
		part, ok := list.DeepCopyObject().(client.ObjectList)
		if !ok {
			return c.refuse()
		}
		if err := c.Client.List(ctx, part, append(append([]client.ListOption{}, opts...), client.InNamespace(ns))...); err != nil {
			return err
		}
		got, err := apimeta.ExtractList(part)
		if err != nil {
			return err
		}
		items = append(items, got...)
	}
	return apimeta.SetList(list, items)
}

// isConfigMapList reports a list of ConfigMaps, the only kind the tree
// rules are read from.
func isConfigMapList(list client.ObjectList) bool {
	switch l := list.(type) {
	case *corev1.ConfigMapList:
		return true
	case *unstructured.UnstructuredList:
		return l.GetAPIVersion() == "v1" && l.GetKind() == "ConfigMapList"
	}
	return false
}

// treeRules reports the collector's read of the platform's custom tree
// rules: ConfigMaps labelled as resource rules in the KubeVela namespace.
// They are configuration the platform installs, not tenant objects, and
// decide how every tree is built.
func treeRules(o *client.ListOptions) bool {
	return o.Namespace == velatypes.DefaultKubeVelaNS && o.LabelSelector != nil &&
		strings.Contains(o.LabelSelector.String(), oam.LabelResourceRules)
}

// pruneTrees removes every tree node whose namespace the allowlist does not
// cover, or that has none, with everything under it, and returns how many
// nodes it removed. Whatever turns a node into output or into a further read
// (a log stream, a live read, a handle) therefore never sees one.
func pruneTrees(applied []querytypes.AppliedResource, allowed func(string) bool) int {
	dropped := 0
	var count func(n *querytypes.ResourceTreeNode) int
	count = func(n *querytypes.ResourceTreeNode) int {
		total := 1
		for _, l := range n.LeafNodes {
			if l != nil {
				total += count(l)
			}
		}
		return total
	}
	var prune func(n *querytypes.ResourceTreeNode)
	prune = func(n *querytypes.ResourceTreeNode) {
		kept := n.LeafNodes[:0]
		for _, l := range n.LeafNodes {
			if l == nil {
				continue
			}
			if !allowed(l.Namespace) {
				dropped += count(l)
				continue
			}
			prune(l)
			kept = append(kept, l)
		}
		n.LeafNodes = kept
	}
	for i := range applied {
		if applied[i].ResourceTree != nil {
			prune(applied[i].ResourceTree)
		}
	}
	return dropped
}
