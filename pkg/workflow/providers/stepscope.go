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

package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"cuelang.org/go/cue"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/singleton"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	wfprovidertypes "github.com/kubevela/workflow/pkg/providers/types"
	wftypes "github.com/kubevela/workflow/pkg/types"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// StepDefinitions answers which WorkflowStepDefinition a running step of one
// Application belongs to, so the step's kube calls can be confined by the
// tier of the definition that wrote them.
type StepDefinitions struct {
	byName map[string]renderscope.DefinitionRef
	// loops are the workflow's forEach steps. A pass renames the steps it
	// runs (<loop>-<label> for a single step, <loop>-<label>-<sub> for a
	// group's sub-step), so a running name is matched back to the body step
	// it was expanded from.
	loops []forEachLoop
}

// forEachLoop is a forEach step's name and the body its passes repeat.
type forEachLoop struct {
	name  string
	group bool
	body  []loopStep
}

type loopStep struct {
	name string
	ref  renderscope.DefinitionRef
}

// NewStepDefinitions maps each step of steps, sub-steps included, to its
// definition in defs (the ApplicationRevision's snapshot). Built-in step types
// are platform tier. A type missing from defs, and a running step name that
// is neither a step of the workflow nor a pass of one of its forEach steps,
// is tenant tier: the rules fail closed.
func NewStepDefinitions(steps []workflowv1alpha1.WorkflowStep, defs map[string]*v1beta1.WorkflowStepDefinition) *StepDefinitions {
	sd := &StepDefinitions{byName: map[string]renderscope.DefinitionRef{}}
	refOf := func(typ string) renderscope.DefinitionRef {
		ref := renderscope.DefinitionRef{Kind: v1beta1.WorkflowStepDefinitionKind, Name: typ}
		switch def, ok := defs[typ]; {
		case step.IsBuiltinWorkflowStepType(typ):
			ref.Namespace = oam.SystemDefinitionNamespace
		case ok && def != nil:
			ref.Namespace = def.Namespace
		}
		return ref
	}
	for _, s := range steps {
		sd.byName[s.Name] = refOf(s.Type)
		for _, sub := range s.SubSteps {
			sd.byName[sub.Name] = refOf(sub.Type)
		}
		if s.ForEach == nil {
			continue
		}
		loop := forEachLoop{name: s.Name, group: s.Type == wftypes.WorkflowStepTypeStepGroup}
		if loop.group {
			for _, sub := range s.SubSteps {
				loop.body = append(loop.body, loopStep{name: sub.Name, ref: refOf(sub.Type)})
			}
		} else {
			loop.body = []loopStep{{name: s.Name, ref: refOf(s.Type)}}
		}
		sd.loops = append(sd.loops, loop)
	}
	return sd
}

// For returns the definition of the step named stepName.
func (sd *StepDefinitions) For(stepName string) renderscope.DefinitionRef {
	unknown := renderscope.DefinitionRef{Kind: v1beta1.WorkflowStepDefinitionKind}
	if sd == nil {
		return unknown
	}
	if ref, ok := sd.byName[stepName]; ok {
		return ref
	}
	// A forEach pass: <loop>-<label> runs the loop's single body step, and
	// <loop>-<label>-<sub> runs the body sub-step <sub>. A label may hold
	// '-', so every body step the name can be read as is a candidate; the
	// name resolves only when all candidates are of one tier.
	var found []renderscope.DefinitionRef
	for _, loop := range sd.loops {
		if !strings.HasPrefix(stepName, loop.name+"-") || len(stepName) == len(loop.name)+1 {
			continue
		}
		rest := stepName[len(loop.name)+1:]
		for _, b := range loop.body {
			if !loop.group || (strings.HasSuffix(rest, "-"+b.name) && len(rest) > len(b.name)+1) {
				found = append(found, b.ref)
			}
		}
	}
	if len(found) == 0 {
		return unknown
	}
	for _, ref := range found[1:] {
		if renderscope.TierOf(ref.Namespace) != renderscope.TierOf(found[0].Namespace) {
			return unknown
		}
	}
	return found[0]
}

type stepDefinitionsKey struct{}

// WithStepDefinitions records sd in ctx for the steps of one Application.
func WithStepDefinitions(ctx context.Context, sd *StepDefinitions) context.Context {
	return context.WithValue(ctx, stepDefinitionsKey{}, sd)
}

// stepScope returns ctx with the running step's definition recorded, and
// whether the call has a render scope. A call with none is not an
// Application's workflow step (a VelaQL view in the CLI, say); confined
// decides it with renderscope.CheckUnscoped.
func stepScope(ctx context.Context) (context.Context, bool) {
	if _, ok := renderscope.From(ctx); !ok {
		return ctx, false
	}
	sd, _ := ctx.Value(stepDefinitionsKey{}).(*StepDefinitions)
	var name string
	if pCtx := wfprovidertypes.RuntimeParamsFrom(ctx).ProcessContext; pCtx != nil {
		name, _ = pCtx.GetData("stepName").(string)
	}
	return renderscope.WithDefinition(ctx, sd.For(name)), true
}

// asStep returns fns with the running step's definition recorded in each call's
// scope, for providers that make their own checks by it.
func asStep(fns map[string]cuexruntime.ProviderFn) map[string]cuexruntime.ProviderFn {
	out := make(map[string]cuexruntime.ProviderFn, len(fns))
	for do, fn := range fns {
		out[do] = cuexruntime.NativeProviderFn(func(ctx context.Context, v cue.Value) (cue.Value, error) {
			ctx, _ = stepScope(ctx)
			return fn.Call(ctx, v)
		})
	}
	return out
}

// TenantStep reports whether ctx is a call from a workflow step of an
// Application whose definition is tenant tier.
func TenantStep(ctx context.Context) bool {
	sctx, ok := stepScope(ctx)
	if !ok {
		return false
	}
	s, _ := renderscope.From(sctx)
	return s.Tier != renderscope.TierPlatform
}

// kubeCall is what the kube providers' parameters say about the objects a
// call touches.
type kubeCall struct {
	Value    json.RawMessage `json:"value,omitempty"`
	Resource *unstructured.Unstructured
	Filter   *struct {
		Namespace string `json:"namespace,omitempty"`
	} `json:"filter,omitempty"`
	Cluster string `json:"cluster,omitempty"`
	// PatchCluster is the app.oam.dev/cluster label a patch sets, if any.
	PatchCluster string `json:"-"`
}

// decodeKubeCall reads the fields the checks need from v, the provider's
// $params (or, for the legacy op package, the call itself), one field at a
// time: a patch's patch field need not be concrete.
func decodeKubeCall(v cue.Value) (kubeCall, error) {
	var c kubeCall
	field := func(name string, into any) error {
		f := v.LookupPath(cue.ParsePath(name))
		if !f.Exists() {
			return nil
		}
		b, err := f.MarshalJSON()
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		return json.Unmarshal(b, into)
	}
	if err := field("value", &c.Value); err != nil {
		return c, err
	}
	if err := field("resource", &c.Resource); err != nil {
		return c, err
	}
	if err := field("filter", &c.Filter); err != nil {
		return c, err
	}
	if err := field("cluster", &c.Cluster); err != nil {
		return c, err
	}
	if l := v.LookupPath(cue.MakePath(cue.Str("patch"), cue.Str("metadata"), cue.Str("labels"), cue.Str(oam.LabelAppCluster))); l.Exists() {
		c.PatchCluster, _ = l.String()
	}
	return c, nil
}

// writeCluster is the cluster dispatch sends obj to: the one its
// app.oam.dev/cluster label names, else the call's.
func writeCluster(cluster string, obj *unstructured.Unstructured) string {
	if labelled := oam.GetCluster(obj); labelled != "" {
		return labelled
	}
	return cluster
}

func (c kubeCall) object() (*unstructured.Unstructured, error) {
	if len(c.Value) == 0 || string(c.Value) == "null" {
		return &unstructured.Unstructured{Object: map[string]interface{}{}}, nil
	}
	obj := &unstructured.Unstructured{}
	if err := json.Unmarshal(c.Value, &obj.Object); err != nil {
		return nil, err
	}
	return obj, nil
}

func (c kubeCall) objects() ([]*unstructured.Unstructured, error) {
	var list []map[string]interface{}
	if err := json.Unmarshal(c.Value, &list); err != nil {
		return nil, err
	}
	out := make([]*unstructured.Unstructured, 0, len(list))
	for _, o := range list {
		out = append(out, &unstructured.Unstructured{Object: o})
	}
	return out, nil
}

// confineKube returns the kube providers in fns with each read checked by
// renderscope.CheckRead and each write by renderscope.CheckWrite before it
// runs. legacyShape is true for the op package, whose calls carry their
// parameters at the top level rather than under $params.
func confineKube(fns map[string]cuexruntime.ProviderFn, legacyShape bool) map[string]cuexruntime.ProviderFn {
	out := make(map[string]cuexruntime.ProviderFn, len(fns))
	for do, fn := range fns {
		check, ok := kubeChecks[do]
		if !ok {
			out[do] = fn
			continue
		}
		out[do] = confined(fn, do, check, legacyShape)
	}
	return out
}

type kubeCheck func(ctx context.Context, cli client.Client, c kubeCall) error

var kubeChecks = map[string]kubeCheck{
	"read": func(ctx context.Context, cli client.Client, c kubeCall) error {
		obj, err := c.object()
		if err != nil {
			return err
		}
		t := renderscope.TargetOf(cli, c.Cluster, obj)
		if t.Namespaced && t.Namespace == "" {
			t.Namespace = "default" // as the provider reads it
		}
		return renderscope.CheckRead(ctx, t)
	},
	"list": func(ctx context.Context, cli client.Client, c kubeCall) error {
		obj := c.Resource
		if obj == nil {
			o, err := c.object()
			if err != nil {
				return err
			}
			obj = o
		}
		var ns string
		if c.Filter != nil {
			ns = c.Filter.Namespace
		}
		return renderscope.CheckRead(ctx, renderscope.ListTargetOf(cli, c.Cluster, obj, ns))
	},
	"apply": func(ctx context.Context, cli client.Client, c kubeCall) error {
		obj, err := c.object()
		if err != nil {
			return err
		}
		return renderscope.CheckWrite(ctx, renderscope.TargetOf(cli, writeCluster(c.Cluster, obj), obj))
	},
	"apply-in-parallel": func(ctx context.Context, cli client.Client, c kubeCall) error {
		objs, err := c.objects()
		if err != nil {
			return err
		}
		for _, obj := range objs {
			if err := renderscope.CheckWrite(ctx, renderscope.TargetOf(cli, writeCluster(c.Cluster, obj), obj)); err != nil {
				return err
			}
		}
		return nil
	},
	"patch": func(ctx context.Context, cli client.Client, c kubeCall) error {
		obj, err := c.object()
		if err != nil {
			return err
		}
		t := renderscope.TargetOf(cli, c.Cluster, obj)
		if t.Namespaced && t.Namespace == "" {
			t.Namespace = "default" // as the provider patches it
		}
		if err := renderscope.CheckWrite(ctx, t); err != nil {
			return err
		}
		// The patched object is dispatched to the cluster its label names:
		// the patch's, else the live object's.
		labelled := c.PatchCluster
		if labelled == "" {
			live := &unstructured.Unstructured{}
			live.SetGroupVersionKind(obj.GroupVersionKind())
			switch err := cli.Get(pkgmulticluster.WithCluster(ctx, c.Cluster), client.ObjectKey{Namespace: t.Namespace, Name: t.Name}, live); {
			case err == nil:
				labelled = oam.GetCluster(live)
			case !apierrors.IsNotFound(err):
				return fmt.Errorf("cannot read %s %s/%s to learn the cluster it is dispatched to: %w", obj.GetKind(), t.Namespace, t.Name, err)
			}
		}
		if labelled == "" || labelled == c.Cluster {
			return nil
		}
		t.Cluster = labelled
		return renderscope.CheckWrite(ctx, t)
	},
	"delete": func(ctx context.Context, cli client.Client, c kubeCall) error {
		obj, err := c.object()
		if err != nil {
			return err
		}
		if c.Filter != nil {
			// deletes every object of the type matching the filter: for an
			// Application outside vela-system, only where it may also list them
			t := renderscope.ListTargetOf(cli, c.Cluster, obj, c.Filter.Namespace)
			if s, _ := renderscope.From(ctx); s.AppNamespace != oam.SystemDefinitionNamespace {
				if err := renderscope.CheckRead(ctx, t); err != nil {
					return err
				}
			}
			return renderscope.CheckWrite(ctx, t)
		}
		return renderscope.CheckWrite(ctx, renderscope.TargetOf(cli, writeCluster(c.Cluster, obj), obj))
	},
}

// paramKeys are the parameter names, level by level, that the kube, query
// and ql providers decode into structs and the checks read. A nil entry is a
// leaf: an object (decoded case-sensitively), a map, or a value the checks
// do not read inside.
type paramKeys map[string]paramKeys

var callParams = paramKeys{
	"value": nil, "values": nil, "resource": nil, "patch": nil, "options": nil,
	"filter":  {"namespace": nil, "matchingLabels": nil},
	"cluster": nil, "namespace": nil, "pod": nil,
	"app": {"name": nil, "namespace": nil, "filter": nil, "withStatus": nil, "withTree": nil},
}

// callKeys are the keys of a call: its parameters at the top level for the
// legacy op and ql packages (legacyShape), under $params otherwise.
func callKeys(legacyShape bool) paramKeys {
	if legacyShape {
		return callParams
	}
	return paramKeys{"$params": callParams}
}

// checkParamSpelling refuses a call with a key that matches a parameter name
// in keys only case-insensitively, at any level keys describes. The providers
// decode with encoding/json, which matches keys case-insensitively, while the
// checks read each parameter by its exact name, so both must see one key.
func checkParamSpelling(v cue.Value, keys paramKeys, at string) error {
	if v.IncompleteKind() != cue.StructKind {
		return nil
	}
	iter, err := v.Fields()
	if err != nil {
		return nil //nolint:nilerr // the provider's decode reports it
	}
	for iter.Next() {
		key := iter.Selector().Unquoted()
		if sub, ok := keys[key]; ok {
			if sub != nil {
				if err := checkParamSpelling(iter.Value(), sub, at+key+"."); err != nil {
					return err
				}
			}
			continue
		}
		for name := range keys {
			if strings.EqualFold(key, name) { // as encoding/json matches keys
				return fmt.Errorf("parameter %s%s matches %s%s only in case; spell it %q", at, key, at, name, name)
			}
		}
	}
	return nil
}

// confined runs fn after check. A call with no render scope is not an
// Application's workflow step: it is allowed outside vela-core (the CLI's
// VelaQL views) and refused in it (renderscope.SetScopeRequired).
func confined(fn cuexruntime.ProviderFn, do string, check kubeCheck, legacyShape bool) cuexruntime.ProviderFn {
	access := renderscope.Write
	if do == "read" || do == "list" {
		access = renderscope.Read
	}
	return cuexruntime.NativeProviderFn(func(ctx context.Context, v cue.Value) (cue.Value, error) {
		sctx, ok := stepScope(ctx)
		if !ok {
			if err := renderscope.CheckUnscoped(ctx, access, "an object (kube "+do+")"); err != nil {
				return v, err
			}
			return fn.Call(ctx, v)
		}
		if err := checkParamSpelling(v, callKeys(legacyShape), ""); err != nil {
			return v, err
		}
		params := v
		if !legacyShape {
			params = v.LookupPath(cue.ParsePath("$params"))
		}
		c, err := decodeKubeCall(params)
		if err != nil {
			return v, err
		}
		cli := wfprovidertypes.RuntimeParamsFrom(ctx).KubeClient
		if cli == nil {
			cli = singleton.KubeClient.Get()
		}
		if err := check(sctx, cli, c); err != nil {
			return v, err
		}
		return fn.Call(ctx, v)
	})
}

// queryCall is what the query and ql providers' parameters say they read.
type queryCall struct {
	AppName      string
	AppNamespace string
	// ObjectNamespace is the namespace of the object whose events are
	// searched.
	ObjectNamespace string
	Cluster         string
	Namespace       string
	Pod             string
}

// decodeQueryCall reads the fields the query checks need, one field at a
// time, from where the provider decodes them: the call itself for the legacy
// ql package (legacyShape), its $params otherwise.
func decodeQueryCall(v cue.Value, legacyShape bool) (queryCall, error) {
	if !legacyShape {
		v = v.LookupPath(cue.ParsePath("$params"))
	}
	var c queryCall
	for path, into := range map[string]*string{
		"app.name": &c.AppName, "app.namespace": &c.AppNamespace,
		"value.metadata.namespace": &c.ObjectNamespace,
		"cluster":                  &c.Cluster, "namespace": &c.Namespace, "pod": &c.Pod,
	} {
		f := v.LookupPath(cue.ParsePath(path))
		if !f.Exists() {
			continue
		}
		s, err := f.String()
		if err != nil {
			return c, fmt.Errorf("read %s: %w", path, err)
		}
		*into = s
	}
	return c, nil
}

// applicationKind is the type a read of an Application's resource tree is
// checked as: reading another Application's resources is reading in its
// namespace.
var applicationKind = schema.GroupKind{Group: v1beta1.Group, Kind: v1beta1.ApplicationKind}

func appTreeRead(ctx context.Context, c queryCall) error {
	return renderscope.CheckRead(ctx, renderscope.Target{
		Namespace: c.AppNamespace, Name: c.AppName, GroupKind: applicationKind, Namespaced: true,
	})
}

// treeItemsRead checks, for a read of another Application's resources, each
// object out reports in that Application's namespace on the hub, as reading
// it directly is checked: so a type the read grant excepts, or a Secret, is
// refused. The reading Application's own tree, and objects in other
// namespaces or on other clusters, are not checked here.
func treeItemsRead(ctx context.Context, c queryCall, out cue.Value, legacyShape bool) error {
	if s, ok := renderscope.From(ctx); !ok || c.AppNamespace == "" || c.AppNamespace == s.AppNamespace {
		return nil
	}
	path := "$returns.list"
	if legacyShape {
		path = "list"
	}
	list := out.LookupPath(cue.ParsePath(path))
	if list.Kind() != cue.ListKind {
		return nil // nothing was returned
	}
	iter, err := list.List()
	if err != nil {
		return err
	}
	str := func(v cue.Value, path string) string {
		s, _ := v.LookupPath(cue.ParsePath(path)).String()
		return s
	}
	for iter.Next() {
		item := iter.Value()
		cluster := str(item, "cluster")
		ref := item
		for _, sub := range []string{"object", "ref"} {
			if o := item.LookupPath(cue.ParsePath(sub)); o.Exists() {
				ref = o
				break
			}
		}
		ns, name := str(ref, "metadata.namespace"), str(ref, "metadata.name")
		if ns == "" && name == "" {
			ns, name = str(ref, "namespace"), str(ref, "name")
		}
		if ns != c.AppNamespace || !pkgmulticluster.IsLocal(cluster) {
			continue
		}
		gv, _ := schema.ParseGroupVersion(str(ref, "apiVersion"))
		if err := renderscope.CheckRead(ctx, renderscope.Target{
			Namespace: ns, Name: name, GroupKind: gv.WithKind(str(ref, "kind")).GroupKind(), Namespaced: true,
		}); err != nil {
			return err
		}
	}
	return nil
}

// treeReads are the query functions that return an Application's resources.
var treeReads = map[string]bool{
	"listResourcesInApp": true, "listAppliedResources": true, "collectResources": true, "collectServiceEndpoints": true,
}

// queryChecks decide each query and ql provider function by what it reads.
var queryChecks = map[string]func(ctx context.Context, c queryCall) error{
	"listResourcesInApp":      appTreeRead,
	"listAppliedResources":    appTreeRead,
	"collectResources":        appTreeRead,
	"collectServiceEndpoints": appTreeRead,
	"searchEvents": func(ctx context.Context, c queryCall) error {
		return renderscope.CheckRead(ctx, renderscope.Target{
			Cluster: c.Cluster, Namespace: c.ObjectNamespace, GroupKind: schema.GroupKind{Kind: "Event"}, Namespaced: true, List: true,
		})
	},
	"collectLogsInPod": func(ctx context.Context, c queryCall) error {
		return renderscope.CheckRead(ctx, renderscope.Target{
			Cluster: c.Cluster, Namespace: c.Namespace, Name: c.Pod, GroupKind: renderscope.PodLogs, Namespaced: true,
		})
	},
}

// confineQuery returns the query (or legacy ql) providers in fns with each
// read checked by renderscope.CheckRead, by the running step's scope, before
// it runs. A function with no check is refused when a scope is recorded: a
// new read must be given one before a step may call it. legacyShape is true
// for the ql package, whose calls carry their parameters at the top level.
func confineQuery(fns map[string]cuexruntime.ProviderFn, legacyShape bool) map[string]cuexruntime.ProviderFn {
	out := make(map[string]cuexruntime.ProviderFn, len(fns))
	for do, fn := range fns {
		// The query and ql packages include the legacy kube providers: those are checked as
		// the op package checks them, a write as a write, scoped or not.
		if kc, ok := kubeChecks[do]; ok {
			out[do] = confined(fn, do, kc, true)
			continue
		}
		check := queryChecks[do]
		out[do] = cuexruntime.NativeProviderFn(func(ctx context.Context, v cue.Value) (cue.Value, error) {
			sctx, ok := stepScope(ctx)
			if !ok {
				if err := renderscope.CheckUnscoped(ctx, renderscope.Read, "an Application's resources (query "+do+")"); err != nil {
					return v, err
				}
				return fn.Call(ctx, v)
			}
			if check == nil {
				return v, fmt.Errorf("query %s is not available to workflow steps", do)
			}
			if err := checkParamSpelling(v, callKeys(legacyShape), ""); err != nil {
				return v, err
			}
			c, err := decodeQueryCall(v, legacyShape)
			if err != nil {
				return v, err
			}
			if err := check(sctx, c); err != nil {
				return v, err
			}
			out, err := fn.Call(ctx, v)
			if err == nil && treeReads[do] {
				if err := treeItemsRead(sctx, c, out, legacyShape); err != nil {
					return v, err
				}
			}
			return out, err
		})
	}
	return out
}
