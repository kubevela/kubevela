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

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// liveWorkloadOutput reads the live workload a component renders, for its traits
// to see as context.output. It returns nil, with no error, when the Application
// has not applied that object.
//
// The workload's kind, name and cluster come from the Application's author, so
// the read is guarded twice. It is made as the Application's requester, so
// AuthenticateApplication holds for it as for the component's other reads and
// writes. And it is made only for an object the Application's resource tracker
// records for this component, so an object of the same name that this
// Application does not manage never reaches its templates.
func (h *AppHandler) liveWorkloadOutput(ctx context.Context, wl *appfile.Component, ctxData *velaprocess.ContextData) (map[string]interface{}, error) {
	tempCtx := appfile.NewBasicContext(*ctxData, wl.Params)
	if err := wl.EvalContext(tempCtx); err != nil {
		return nil, errors.WithMessagef(err, "evaluate context for workload %s", wl.Name)
	}
	base, _ := tempCtx.Output()
	workload, err := base.Unstructured()
	if err != nil {
		return nil, errors.WithMessagef(err, "render workload %s", wl.Name)
	}
	return h.readTrackedWorkload(ctx, tempCtx, workload, ctxData)
}

// readTrackedWorkload reads workload, as rendered for ctxData, from the cluster:
// as the Application's requester, and only when the resource tracker records it
// and the object read is one the Application's ownership check accepts.
func (h *AppHandler) readTrackedWorkload(ctx context.Context, pctx process.Context, workload *unstructured.Unstructured, ctxData *velaprocess.ContextData) (map[string]interface{}, error) {
	if workload.GetName() == "" {
		workload.SetName(ctxData.CompName)
	}
	cluster := oam.GetCluster(workload)
	if cluster == "" {
		cluster = ctxData.Cluster
	}
	mr, tracked := h.trackedWorkload(ctxData.CompName, workload, cluster, ctxData.Namespace)
	if !tracked {
		return nil, nil
	}
	readCtx := multicluster.ContextWithClusterName(auth.ContextWithUserInfo(ctx, h.app), cluster)
	object, err := util.GetResourceFromObj(readCtx, pctx, workload, h.Client, ctxData.Namespace, map[string]string{
		oam.LabelOAMResourceType: oam.ResourceTypeWorkload,
		oam.LabelAppComponent:    ctxData.CompName,
		oam.LabelAppName:         ctxData.AppName,
	}, "")
	if err != nil {
		return nil, err
	}
	// Being recorded is not enough: without the pre-dispatch dry run a manifest is
	// recorded before its apply, so an object the apply then refused as not this
	// Application's is recorded too.
	if !h.resourceKeeper.AppliesOver(mr, &unstructured.Unstructured{Object: object}) {
		return nil, nil
	}
	return object, nil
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
