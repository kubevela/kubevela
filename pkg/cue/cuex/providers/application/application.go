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

// Package application serves `vela/application`: typed reads of Applications
// and their revisions.
//
// Results are summaries of our own shape rather than the objects, so a
// definition does not depend on the layout of the Application's status.
package application

import (
	"context"
	_ "embed"
	"fmt"
	"sort"
	"time"

	"github.com/kubevela/pkg/cue/cuex/providers"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/appstatus"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
)

// ProviderName is the name a template imports as `vela/application`.
const ProviderName = "application"

// maxListItems is the most objects one call may return. A variable so tests
// can lower it.
var maxListItems = 500

// GetVars are the inputs of #Get and #Revisions.
type GetVars struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

// ListVars are the inputs of #List.
type ListVars struct {
	Namespace string            `json:"namespace,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
}

// Summary is the state of one Application.
type Summary struct {
	Name           string            `json:"name"`
	Namespace      string            `json:"namespace"`
	Labels         map[string]string `json:"labels"`
	Phase          string            `json:"phase"`
	Healthy        bool              `json:"healthy"`
	Stale          bool              `json:"stale"`
	Revision       string            `json:"revision"`
	PublishVersion string            `json:"publishVersion"`
	CreatedAt      string            `json:"createdAt"`
}

// Component is a component of an Application's spec.
type Component struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// Trait is the health of one trait.
type Trait struct {
	Type    string `json:"type"`
	Healthy bool   `json:"healthy"`
	Pending bool   `json:"pending"`
	Message string `json:"message"`
}

// Service is the health of a component in one place it is deployed.
type Service struct {
	Name      string  `json:"name"`
	Cluster   string  `json:"cluster"`
	Namespace string  `json:"namespace"`
	Healthy   bool    `json:"healthy"`
	Message   string  `json:"message"`
	Traits    []Trait `json:"traits"`
}

// StepState is the state of a workflow step or sub-step.
type StepState struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Phase   string `json:"phase"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// Step is a workflow step and its sub-steps.
type Step struct {
	StepState `json:",inline"`
	SubSteps  []StepState `json:"subSteps"`
}

// Workflow is the state of an Application's last workflow run.
type Workflow struct {
	Mode       string `json:"mode"`
	Phase      string `json:"phase"`
	Suspended  bool   `json:"suspended"`
	Terminated bool   `json:"terminated"`
	Finished   bool   `json:"finished"`
	Message    string `json:"message"`
	Steps      []Step `json:"steps"`
}

// GetResult is what #Get returns.
type GetResult struct {
	Summary    `json:",inline"`
	Found      bool        `json:"found"`
	Components []Component `json:"components"`
	Services   []Service   `json:"services"`
	Workflow   *Workflow   `json:"workflow,omitempty"`
}

// ListResult is what #List returns.
type ListResult struct {
	Applications []Summary `json:"applications"`
}

// Revision is one ApplicationRevision.
type Revision struct {
	Name           string `json:"name"`
	Revision       int    `json:"revision"`
	PublishVersion string `json:"publishVersion"`
	Succeeded      bool   `json:"succeeded"`
	CreatedAt      string `json:"createdAt"`
}

// RevisionsResult is what #Revisions returns.
type RevisionsResult struct {
	Revisions []Revision `json:"revisions"`
}

type (
	// GetParams is the params of #Get and #Revisions.
	GetParams providers.Params[GetVars]
	// GetReturns is the returns of #Get.
	GetReturns providers.Returns[GetResult]
	// ListParams is the params of #List.
	ListParams providers.Params[ListVars]
	// ListReturns is the returns of #List.
	ListReturns providers.Returns[ListResult]
	// RevisionsReturns is the returns of #Revisions.
	RevisionsReturns providers.Returns[RevisionsResult]
)

//go:embed application.cue
var template string

// GetTemplate returns the package's CUE template.
func GetTemplate() string { return template }

// GetProviders returns the package's functions.
func GetProviders() map[string]cuexruntime.ProviderFn {
	return map[string]cuexruntime.ProviderFn{
		"get":       cuexruntime.GenericProviderFn[GetParams, GetReturns](Get),
		"list":      cuexruntime.GenericProviderFn[ListParams, ListReturns](List),
		"revisions": cuexruntime.GenericProviderFn[GetParams, RevisionsReturns](Revisions),
	}
}

// Package is `vela/application`.
var Package = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, template, GetProviders()))

// Get reads one Application.
func Get(ctx context.Context, p *GetParams) (*GetReturns, error) {
	if p.Params.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	ns, err := allow(ctx, read{verb: "get", kind: v1beta1.ApplicationKind, resource: "applications", namespace: p.Params.Namespace, name: p.Params.Name})
	if err != nil {
		return nil, err
	}
	app := &v1beta1.Application{}
	// The hub's direct client, not the workflow's: a sharded controller caches
	// only its own Applications, and would report another shard's as missing.
	err = singleton.KubeClient.Get().Get(ctx, client.ObjectKey{Namespace: ns, Name: p.Params.Name}, app)
	switch {
	case apierrors.IsNotFound(err):
		return &GetReturns{Returns: GetResult{
			Summary:    Summary{Name: p.Params.Name, Namespace: ns, Labels: map[string]string{}},
			Components: []Component{}, Services: []Service{},
		}}, nil
	case err != nil:
		return nil, err
	}
	out := describe(app)
	return &GetReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// List reads the Applications of one namespace.
func List(ctx context.Context, p *ListParams) (*ListReturns, error) {
	ns, err := allow(ctx, read{verb: "list", kind: v1beta1.ApplicationKind, resource: "applications", namespace: p.Params.Namespace})
	if err != nil {
		return nil, err
	}
	apps := &v1beta1.ApplicationList{}
	if err := list(ctx, apps, ns, p.Params.Labels); err != nil {
		return nil, err
	}
	out := ListResult{Applications: make([]Summary, 0, len(apps.Items))}
	for i := range apps.Items {
		out.Applications = append(out.Applications, summarize(&apps.Items[i]))
	}
	sort.Slice(out.Applications, func(i, j int) bool { return out.Applications[i].Name < out.Applications[j].Name })
	return &ListReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// Revisions reads the revisions of one Application.
func Revisions(ctx context.Context, p *GetParams) (*RevisionsReturns, error) {
	if p.Params.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	ns, err := allow(ctx, read{verb: "list", kind: v1beta1.ApplicationRevisionKind, resource: "applicationrevisions", namespace: p.Params.Namespace})
	if err != nil {
		return nil, err
	}
	revs := &v1beta1.ApplicationRevisionList{}
	if err := list(ctx, revs, ns, map[string]string{oam.LabelAppName: p.Params.Name}); err != nil {
		return nil, err
	}
	out := RevisionsResult{Revisions: make([]Revision, 0, len(revs.Items))}
	for i := range revs.Items {
		rev := &revs.Items[i]
		n, err := oamutil.ExtractRevisionNum(rev.Name, "-")
		if err != nil {
			return nil, fmt.Errorf("ApplicationRevision %s/%s: %w", ns, rev.Name, err)
		}
		out.Revisions = append(out.Revisions, Revision{
			Name: rev.Name, Revision: n, PublishVersion: rev.Annotations[oam.AnnotationPublishVersion],
			Succeeded: rev.Status.Succeeded, CreatedAt: timestamp(rev.CreationTimestamp),
		})
	}
	sort.Slice(out.Revisions, func(i, j int) bool { return out.Revisions[i].Revision < out.Revisions[j].Revision })
	return &RevisionsReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// list reads into l, refusing a result of more than maxListItems rather than
// cutting it short, since a partial list would read as the whole one.
func list(ctx context.Context, l client.ObjectList, namespace string, labels map[string]string) error {
	if err := singleton.KubeClient.Get().List(ctx, l, client.InNamespace(namespace), client.MatchingLabels(labels),
		client.Limit(int64(maxListItems))); err != nil {
		return err
	}
	if l.GetContinue() != "" {
		return fmt.Errorf("namespace %s has more than %d matches, the most one call may return; narrow it with labels", namespace, maxListItems)
	}
	return nil
}

// read is what a call reads, for the checks.
type read struct {
	verb, kind, resource, namespace, name string
}

// allow holds r to the rules every definition's reads follow, and returns the
// namespace it reads: the one named, else the calling Application's.
func allow(ctx context.Context, r read) (string, error) {
	scope, scoped := renderscope.From(ctx)
	if r.namespace == "" {
		r.namespace = scope.AppNamespace
	}
	if r.namespace == "" {
		return "", fmt.Errorf("namespace is required outside an Application")
	}
	if !scoped {
		return r.namespace, renderscope.CheckUnscoped(ctx, renderscope.Read, r.kind+" "+r.namespace+"/"+r.name)
	}
	if err := renderscope.CheckRead(ctx, renderscope.Target{
		Namespace: r.namespace, Name: r.name, Namespaced: true, List: r.verb == "list",
		GroupKind: v1beta1.SchemeGroupVersion.WithKind(r.kind).GroupKind(),
	}); err != nil {
		return "", err
	}
	return r.namespace, review(ctx, r)
}

// review asks, under authentication, whether the Application's user may make
// the read, since the client makes it as the controller.
func review(ctx context.Context, r read) error {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		return nil
	}
	user, _ := velaconfig.ConsumerUserFrom(ctx)
	if id, ok := auth.ApplicationIdentityFrom(ctx); ok && id.User != nil && id.User.GetName() != "" {
		user = id.User
	}
	if user == nil {
		return fmt.Errorf("refusing to %s %s in namespace %s: there is no Application user to authorise the read for", r.verb, r.resource, r.namespace)
	}
	allowed, err := auth.UserCan(auth.ContextClearUserInfo(ctx), singleton.KubeClient.Get(), auth.UserInfoOf(user), authorizationv1.ResourceAttributes{
		Verb: r.verb, Group: v1beta1.Group, Version: v1beta1.Version, Resource: r.resource, Namespace: r.namespace, Name: r.name,
	})
	if err != nil {
		return err
	}
	if !allowed {
		return apierrors.NewForbidden(v1beta1.SchemeGroupVersion.WithResource(r.resource).GroupResource(), r.name,
			fmt.Errorf("the Application's user %q may not %s %s in namespace %q", user.GetName(), r.verb, r.resource, r.namespace))
	}
	return nil
}

func summarize(app *v1beta1.Application) Summary {
	s := Summary{
		Name: app.Name, Namespace: app.Namespace, Labels: map[string]string{},
		Phase:          string(app.Status.Phase),
		Healthy:        appstatus.Healthy(app),
		Stale:          app.Status.ObservedGeneration < app.Generation,
		PublishVersion: app.Annotations[oam.AnnotationPublishVersion],
		CreatedAt:      timestamp(app.CreationTimestamp),
	}
	for k, v := range app.Labels {
		s.Labels[k] = v
	}
	if app.Status.LatestRevision != nil {
		s.Revision = app.Status.LatestRevision.Name
	}
	return s
}

func describe(app *v1beta1.Application) GetResult {
	out := GetResult{Summary: summarize(app), Found: true,
		Components: make([]Component, 0, len(app.Spec.Components)), Services: make([]Service, 0, len(app.Status.Services))}
	for _, c := range app.Spec.Components {
		out.Components = append(out.Components, Component{Name: c.Name, Type: c.Type})
	}
	for _, s := range app.Status.Services {
		svc := Service{Name: s.Name, Cluster: s.Cluster, Namespace: s.Namespace, Healthy: s.Healthy, Message: s.Message,
			Traits: make([]Trait, 0, len(s.Traits))}
		for _, t := range s.Traits {
			svc.Traits = append(svc.Traits, Trait{Type: t.Type, Healthy: t.Healthy, Pending: t.Pending, Message: t.Message})
		}
		out.Services = append(out.Services, svc)
	}
	out.Workflow = describeWorkflow(app.Status.Workflow)
	return out
}

func describeWorkflow(wf *common.WorkflowStatus) *Workflow {
	if wf == nil {
		return nil
	}
	out := &Workflow{Mode: wf.Mode, Phase: string(wf.Phase), Suspended: wf.Suspend, Terminated: wf.Terminated,
		Finished: wf.Finished, Message: wf.Message, Steps: make([]Step, 0, len(wf.Steps))}
	for _, s := range wf.Steps {
		step := Step{StepState: describeStep(s.StepStatus), SubSteps: make([]StepState, 0, len(s.SubStepsStatus))}
		for _, sub := range s.SubStepsStatus {
			step.SubSteps = append(step.SubSteps, describeStep(sub))
		}
		out.Steps = append(out.Steps, step)
	}
	return out
}

func describeStep(s workflowv1alpha1.StepStatus) StepState {
	return StepState{Name: s.Name, Type: s.Type, Phase: string(s.Phase), Reason: s.Reason, Message: s.Message}
}

func timestamp(t metav1.Time) string {
	return t.UTC().Format(time.RFC3339)
}
