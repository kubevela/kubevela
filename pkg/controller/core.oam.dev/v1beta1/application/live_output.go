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

package application

import (
	"context"

	"github.com/kubevela/workflow/pkg/cue/process"
	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	common2 "github.com/oam-dev/kubevela/pkg/controller/common"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// Why a live workload is not handed to traits as context.output.
const (
	liveOutputNotRecorded = "the Application's resource tracker does not record the workload for this component"
	liveOutputNotOwned    = "the workload on the cluster is not one the Application manages"
)

// liveWorkloadOutput reads the live workload a component renders, for its traits
// to see as context.output. When the Application has not applied that object it
// returns nil with no error, and says why in refused.
//
// The read is made as the Application's requester, the identity its writes
// use. The workload's kind, name and cluster come from the Application's
// author, so with AuthenticateApplication on it is guarded further: it is made
// only for an object the Application's resource tracker records for this
// component, and handed over only when the ownership check accepts it, so an
// object of the same name that this Application does not manage never reaches
// its templates. With the gate off those two checks are skipped: the
// controller reads cluster-wide then, and templates can read any object
// through ref-objects, so they would protect nothing.
func (h *AppHandler) liveWorkloadOutput(ctx context.Context, wl *appfile.Component, ctxData *velaprocess.ContextData) (object map[string]interface{}, refused string, err error) {
	tempCtx := appfile.NewBasicContext(*ctxData, wl.Params)
	if err := wl.EvalContext(tempCtx); err != nil {
		return nil, "", errors.WithMessagef(err, "evaluate context for workload %s", wl.Name)
	}
	base, _ := tempCtx.Output()
	workload, err := base.Unstructured()
	if err != nil {
		return nil, "", errors.WithMessagef(err, "render workload %s", wl.Name)
	}
	// Dispatch labels the workload with its type, and ownership policies may
	// select on it.
	util.AddLabels(workload, map[string]string{oam.WorkloadTypeLabel: wl.WorkloadTypeLabel()})
	return h.readTrackedWorkload(ctx, tempCtx, workload, ctxData)
}

// readTrackedWorkload reads workload, as rendered for ctxData, from the cluster,
// as the Application's requester. With AuthenticateApplication on, it reads only
// when the resource tracker records the workload, and returns the object only
// when the Application's ownership check accepts it. A refusal is logged, and
// returned as refused, with a nil object and no error.
func (h *AppHandler) readTrackedWorkload(ctx context.Context, pctx process.Context, workload *unstructured.Unstructured, ctxData *velaprocess.ContextData) (object map[string]interface{}, refused string, err error) {
	if workload.GetName() == "" {
		workload.SetName(ctxData.CompName)
	}
	cluster := oam.GetCluster(workload)
	if cluster == "" {
		cluster = ctxData.Cluster
	}
	readCtx := multicluster.ContextWithClusterName(auth.ContextWithUserInfo(ctx, h.app), cluster)
	read := func() (map[string]interface{}, error) {
		return util.GetResourceFromObj(readCtx, pctx, workload, h.Client, ctxData.Namespace, map[string]string{
			oam.LabelOAMResourceType: oam.ResourceTypeWorkload,
			oam.LabelAppComponent:    ctxData.CompName,
			oam.LabelAppName:         ctxData.AppName,
		}, "")
	}
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		object, err = read()
		return object, "", err
	}
	mr, tracked := h.trackedWorkload(ctxData.CompName, workload, cluster, ctxData.Namespace)
	if !tracked {
		h.logLiveOutputRefused(liveOutputNotRecorded, workload, cluster, ctxData)
		return nil, liveOutputNotRecorded, nil
	}
	object, err = read()
	if err != nil {
		return nil, "", err
	}
	// Being recorded is not enough: without the pre-dispatch dry run a manifest is
	// recorded before its apply, so an object the apply then refused as not this
	// Application's is recorded too. Policies are matched against the rendered
	// workload, as dispatch matched them, when the tracker stores no manifest.
	if !h.resourceKeeper.AppliesOver(mr, h.renderedForPolicies(workload, ctxData), &unstructured.Unstructured{Object: object}) {
		h.logLiveOutputRefused(liveOutputNotOwned, workload, cluster, ctxData)
		return nil, liveOutputNotOwned, nil
	}
	return object, "", nil
}

// renderedForPolicies is workload with the OAM labels dispatch sets before it
// matches the Application's policies (SetOAMContract).
func (h *AppHandler) renderedForPolicies(workload *unstructured.Unstructured, ctxData *velaprocess.ContextData) *unstructured.Unstructured {
	desired := workload.DeepCopy()
	if desired.GetNamespace() == "" {
		desired.SetNamespace(ctxData.Namespace)
	}
	util.AddLabels(desired, map[string]string{
		oam.LabelOAMResourceType: oam.ResourceTypeWorkload,
		oam.LabelAppComponent:    ctxData.CompName,
		oam.LabelAppName:         h.app.GetName(),
		oam.LabelAppNamespace:    h.app.GetNamespace(),
	})
	return desired
}

// logLiveOutputRefused says why the traits of a component get no live
// context.output, so a trait that needs it does not fail without a reason.
func (h *AppHandler) logLiveOutputRefused(reason string, workload *unstructured.Unstructured, cluster string, ctxData *velaprocess.ContextData) {
	klog.V(common2.LogDebug).InfoS("live workload not handed to traits as context.output", "reason", reason,
		"app", klog.KObj(h.app), "component", ctxData.CompName, "kind", workload.GetKind(),
		"namespace", ctxData.Namespace, "name", workload.GetName(), "cluster", cluster)
}

// trackedWorkload returns the resource tracker entry for obj, read from cluster
// and ns, as applied for component, by this or an earlier revision of the
// Application, and whether there is one. A cluster-scoped object is recorded
// with no namespace.
func (h *AppHandler) trackedWorkload(component string, obj *unstructured.Unstructured, cluster, ns string) (v1beta1.ManagedResource, bool) {
	if h.resourceKeeper == nil {
		return v1beta1.ManagedResource{}, false
	}
	gk := obj.GroupVersionKind().GroupKind()
	for _, mr := range h.resourceKeeper.RecordedComponentResources(component) {
		if mr.Name == obj.GetName() &&
			mr.GroupVersionKind().GroupKind() == gk &&
			normaliseCluster(mr.Cluster) == normaliseCluster(cluster) &&
			(mr.Namespace == "" || mr.Namespace == ns) {
			return mr, true
		}
	}
	return v1beta1.ManagedResource{}, false
}

// normaliseCluster names the local cluster the one way: a resource tracker
// records it as "" or "local".
func normaliseCluster(c string) string {
	if c == "" {
		return multicluster.ClusterLocalName
	}
	return c
}
