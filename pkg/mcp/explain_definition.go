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
	"fmt"
	"sort"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/definition/nsrestrict"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/schema"
)

const (
	maxRevisionsListed = 10
	maxConsumersListed = 20
)

// Scan bounds. They are variables so tests can lower them; nothing else
// assigns them.
var (
	// maxRevisionsScanned bounds the revisions read to find the newest.
	maxRevisionsScanned = 2000
	// maxConsumerScan bounds the Applications read per namespace when
	// counting consumers; the count says when it hit the bound.
	maxConsumerScan = 2000
)

// ExplainDefinitionInput names the definition to explain.
type ExplainDefinitionInput = DescribeDefinitionInput

// TraitBehaviour is what a trait definition declares about how it applies.
type TraitBehaviour struct {
	AppliesToWorkloads  []string `json:"appliesToWorkloads,omitempty"`
	AppliesToComponents []string `json:"appliesToComponents,omitempty"`
	ConflictsWith       []string `json:"conflictsWith,omitempty"`
	PodDisruptive       bool     `json:"podDisruptive"`
	ManageWorkload      bool     `json:"manageWorkload,omitempty"`
	ControlPlaneOnly    bool     `json:"controlPlaneOnly,omitempty"`
	RevisionEnabled     bool     `json:"revisionEnabled,omitempty"`
	Stage               string   `json:"stage,omitempty"`
	WorkloadRefPath     string   `json:"workloadRefPath,omitempty"`
}

// WorkloadInfo is the workload a component definition declares it produces.
type WorkloadInfo struct {
	Type       string `json:"type,omitempty"`
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

// HealthRules are the CUE expressions the controller evaluates for health
// and custom status. They are returned verbatim; an agent reads them, it
// does not evaluate them.
type HealthRules struct {
	HealthPolicy string `json:"healthPolicy,omitempty"`
	CustomStatus string `json:"customStatus,omitempty"`
	Details      string `json:"details,omitempty"`
}

// RevisionSummary is one DefinitionRevision.
type RevisionSummary struct {
	Name      string     `json:"name"`
	Revision  int64      `json:"revision"`
	Hash      string     `json:"hash,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

// ConsumerSummary counts the Applications that use a definition.
type ConsumerSummary struct {
	Count int `json:"count"`
	// Applications lists up to maxConsumersListed consumers as namespace/name.
	Applications []string `json:"applications"`
	// NamespacesScanned says what the count covers: the allowed namespaces
	// that were read, or "all" when the server has no restriction; empty
	// when no namespace could be read.
	NamespacesScanned []string `json:"namespacesScanned"`
	Error             string   `json:"error,omitempty"`
}

// ExplainDefinitionOutput is the structured result of explain_definition.
type ExplainDefinitionOutput struct {
	DefinitionSummary
	Alias      string `json:"alias,omitempty" jsonschema:"Short alias the definition declares."`
	Deprecated bool   `json:"deprecated,omitempty" jsonschema:"True when the definition is marked deprecated."`
	Hidden     bool   `json:"hidden,omitempty" jsonschema:"True when the definition asks to be hidden from listings."`
	Extends    string `json:"extends,omitempty" jsonschema:"Definition this one extends, if any."`
	Abstract   bool   `json:"abstract,omitempty" jsonschema:"True when the definition is abstract and is only extended, never used directly."`
	// Workload is set for component definitions.
	Workload *WorkloadInfo `json:"workload,omitempty" jsonschema:"For components: the workload type, apiVersion and kind the template declares."`
	// Trait is set for trait definitions.
	Trait *TraitBehaviour `json:"trait,omitempty" jsonschema:"For traits: the workloads and component types it applies to, what it conflicts with, and whether it restarts pods or manages the workload."`
	// RestrictedToNamespaces lists where the definition may be used when
	// the platform restricts it.
	RestrictedToNamespaces []string `json:"restrictedToNamespaces,omitempty" jsonschema:"Namespaces the definition may be used in, when the platform restricts it."`
	// RestrictedBySelector is the label selector restriction, if any.
	RestrictedBySelector string             `json:"restrictedBySelector,omitempty" jsonschema:"Label selector that namespaces must match to use the definition, when the platform restricts it that way."`
	Produces             []ProducedResource `json:"produces" jsonschema:"Kinds the template emits or patches, read from the template without rendering. An entry with no kind is built by an expression and is known only at render."`
	ParameterUsage       []ParameterUsage   `json:"parameterUsage" jsonschema:"Which template fields each parameter flows into."`
	Parameters           map[string]any     `json:"parameters" jsonschema:"JSON Schema of the parameter block."`
	Required             []string           `json:"required" jsonschema:"Top-level parameters with no default, which must be supplied."`
	Health               HealthRules        `json:"health" jsonschema:"Health and custom status rules, verbatim CUE."`
	Revisions            []RevisionSummary  `json:"revisions" jsonschema:"DefinitionRevisions, newest first."`
	Consumers            ConsumerSummary    `json:"consumers" jsonschema:"Applications that use this definition, within the namespaces the server may read."`
	// InspectionError is set when the template could not be parsed; the
	// schema and metadata above are still valid.
	InspectionError string    `json:"inspectionError,omitempty" jsonschema:"Set when the template could not be parsed; the schema and metadata are still valid."`
	Findings        []Finding `json:"findings" jsonschema:"Observations about the definition's own rules, such as a health policy that ignores the auxiliary outputs the template emits. Each cites the definition object."`
	Evidence        []string  `json:"evidence" jsonschema:"Objects this answer was derived from."`
	Meta            Meta      `json:"meta"`
}

// definitionFacts is the type-independent view of one definition object.
type definitionFacts struct {
	summary  DefinitionSummary
	template string
	// schematic names a schematic that is set but is not CUE.
	schematic   string
	labels      map[string]string
	annotations map[string]string
	extends     string
	abstract    bool
	workload    *WorkloadInfo
	trait       *TraitBehaviour
	restricted  []string
	selector    string
	health      HealthRules
	revLabel    string
	resourceVer string
}

func (d *deps) explainDefinition(ctx context.Context, _ *sdk.CallToolRequest, in ExplainDefinitionInput) (*sdk.CallToolResult, ExplainDefinitionOutput, error) {
	out := ExplainDefinitionOutput{Produces: []ProducedResource{}, ParameterUsage: []ParameterUsage{}, Revisions: []RevisionSummary{}, Findings: []Finding{}}
	if in.Name == "" {
		return nil, out, fmt.Errorf("name is required")
	}
	if in.Type != "" && !validDefinitionType(in.Type) {
		return nil, out, fmt.Errorf("unknown definition type %q", in.Type)
	}
	if err := d.definitionNamespaceAllowed(in.Namespace); err != nil {
		return nil, out, err
	}
	cli := d.f.Client()
	if cli == nil {
		return nil, out, errNoConfig
	}
	facts, err := d.findDefinitionFacts(ctx, cli, in)
	if err != nil {
		return nil, out, err
	}
	out.DefinitionSummary = facts.summary
	out.Default = defaultIn(out.DefaultFor, in.Namespace)
	out.Alias = text(facts.annotations[types.AnnoDefinitionAlias])
	out.Deprecated = oam.LifecycleOf(facts.labels, facts.annotations).Deprecated
	out.Hidden = facts.labels[types.LabelDefinitionHidden] == "true"
	out.Extends = facts.extends
	out.Abstract = facts.abstract
	out.Workload = facts.workload
	out.Trait = facts.trait
	if facts.trait != nil && facts.extends != "" {
		if open := inheritableTraitFieldsLeftOpen(facts.trait); len(open) > 0 {
			// With inheritance on, a child trait takes these from its parent
			// (appfile.inheritTraitAttributes); trait shows only its own spec.
			out.Meta.Warnings = append(out.Meta.Warnings, fmt.Sprintf(
				"this trait extends %q and leaves %s empty or false; when definition inheritance is enabled it takes them from its parent, so explain the parent for their values",
				facts.extends, strings.Join(open, ", ")))
		}
	}
	out.RestrictedToNamespaces = facts.restricted
	out.RestrictedBySelector = facts.selector
	out.Health = facts.health
	out.Evidence = []string{fmt.Sprintf("%s %s/%s resourceVersion %s", definitionKind(facts.summary.Type), facts.summary.Namespace, facts.summary.Name, facts.resourceVer)}

	inspected := inspectTemplate(facts.template)
	if inspected.Produces != nil {
		out.Produces = inspected.Produces
	}
	if inspected.Usage != nil {
		out.ParameterUsage = inspected.Usage
	}
	out.InspectionError = inspected.Err
	out.Findings = append(out.Findings, healthCoverageFindings(facts.summary.Type, out.Produces, out.Health, out.Evidence[0])...)
	if inspected.Dynamic {
		out.Meta.Warnings = append(out.Meta.Warnings, "the template computes top-level fields, so it may emit or patch objects that produces does not list; render it with dryrun_application to see them")
	}

	if facts.schematic != "" {
		out.Meta.Warnings = append(out.Meta.Warnings, nonCUESchemaWarning(facts.schematic))
	}
	var schemaWarning string
	out.Parameters, out.Required, _, schemaWarning, err = schema.DescribeParameters(ctx, facts.template)
	if schemaWarning != "" {
		out.Meta.Warnings = append(out.Meta.Warnings, schemaWarning)
	}
	if err != nil {
		inherited := facts.extends != "" || refersToParent(facts.template)
		if inspected.Err == "" && !inherited {
			return nil, out, fmt.Errorf("parameter schema for %s %q: %w", facts.summary.Type, facts.summary.Name, err)
		}
		if inherited {
			out.Meta.Warnings = append(out.Meta.Warnings, "this definition extends another, so its parameter schema is composed with the parent's at render; describe the parent, and render drafts with dryrun_application")
		}
		// The template does not parse: return what the object says about
		// itself with the inspection error instead of failing outright.
		out.Parameters, out.Required = map[string]any{}, []string{}
		if inspected.Err != "" {
			out.Meta.Warnings = append(out.Meta.Warnings, "parameter schema unavailable: the template does not parse")
		}
	}

	var revsCut, revsStopped bool
	out.Revisions, revsCut, revsStopped, err = listDefinitionRevisions(ctx, cli, facts)
	if err != nil {
		out.Meta.Warnings = append(out.Meta.Warnings, "revision history unavailable: "+redactLine(err.Error()))
	} else {
		switch {
		case revsStopped:
			out.Meta.Warnings = append(out.Meta.Warnings, fmt.Sprintf("revision scan stopped after %d entries; the listed revisions are the newest of those read, not necessarily the newest overall", maxRevisionsScanned))
		case revsCut:
			out.Meta.Warnings = append(out.Meta.Warnings, fmt.Sprintf("revision history has more entries than the %d newest listed", maxRevisionsListed))
		}
		out.Evidence = append(out.Evidence, fmt.Sprintf("%d DefinitionRevision objects labelled %s=%s", len(out.Revisions), facts.revLabel, facts.summary.Name))
	}
	out.Consumers = d.countConsumers(ctx, cli, facts.summary.Type, facts.summary.Name)

	warnings := out.Meta.Warnings
	out.Meta = d.meta(ctx)
	out.Meta.Warnings = append(out.Meta.Warnings, warnings...)
	out.Meta.Truncated = out.Meta.Truncated || revsCut
	if out.Consumers.Error != "" {
		// The scan stopped early or failed, so the count does not cover
		// every namespace it names.
		out.Meta.Truncated = true
		out.Meta.Warnings = append(out.Meta.Warnings, "consumer scan incomplete: "+out.Consumers.Error)
	}
	return nil, out, nil
}

// findDefinitionFacts mirrors findDefinition's lookup order but keeps the
// whole object so type-specific facts can be read.
func (d *deps) findDefinitionFacts(ctx context.Context, cli client.Client, in ExplainDefinitionInput) (*definitionFacts, error) {
	namespaces := []string{d.opts.SystemNamespace}
	if in.Namespace != "" && in.Namespace != d.opts.SystemNamespace {
		namespaces = []string{in.Namespace, d.opts.SystemNamespace}
	}
	typesToTry := definitionTypes
	if in.Type != "" {
		typesToTry = []string{in.Type}
	}
	for _, ns := range namespaces {
		for _, t := range typesToTry {
			facts, err := loadDefinitionFacts(ctx, cli, t, ns, in.Name)
			if err == nil {
				return facts, nil
			}
			if !apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("get %s %q in %q: %w", t, in.Name, ns, err)
			}
		}
	}
	return nil, fmt.Errorf("definition %q not found in %v", in.Name, namespaces)
}

func loadDefinitionFacts(ctx context.Context, cli client.Client, defType, ns, name string) (*definitionFacts, error) {
	key := client.ObjectKey{Namespace: ns, Name: name}
	switch defType {
	case DefinitionTypeComponent:
		var o v1beta1.ComponentDefinition
		if err := cli.Get(ctx, key, &o); err != nil {
			return nil, err
		}
		f := &definitionFacts{
			summary:     summarize(defType, &o.ObjectMeta, o.Spec.Version, o.Status.LatestRevision),
			template:    cueTemplate(o.Spec.Schematic),
			schematic:   nonCUESchematic(o.Spec.Schematic),
			labels:      o.Labels,
			annotations: o.Annotations,
			extends:     o.Spec.Extends,
			abstract:    o.Spec.Abstract,
			health:      healthRules(o.Spec.Status),
			revLabel:    oam.LabelComponentDefinitionName,
			resourceVer: o.ResourceVersion,
		}
		if o.Spec.Workload.Type != "" || o.Spec.Workload.Definition.Kind != "" {
			f.workload = &WorkloadInfo{Type: o.Spec.Workload.Type, APIVersion: o.Spec.Workload.Definition.APIVersion, Kind: o.Spec.Workload.Definition.Kind}
		}
		f.restricted, f.selector = restrictionsOf(nsrestrict.Of(&o))
		return f, nil
	case DefinitionTypeTrait:
		var o v1beta1.TraitDefinition
		if err := cli.Get(ctx, key, &o); err != nil {
			return nil, err
		}
		f := &definitionFacts{
			summary:     summarize(defType, &o.ObjectMeta, o.Spec.Version, o.Status.LatestRevision),
			template:    cueTemplate(o.Spec.Schematic),
			schematic:   nonCUESchematic(o.Spec.Schematic),
			labels:      o.Labels,
			annotations: o.Annotations,
			extends:     o.Spec.Extends,
			abstract:    o.Spec.Abstract,
			health:      healthRules(o.Spec.Status),
			revLabel:    oam.LabelTraitDefinitionName,
			resourceVer: o.ResourceVersion,
			trait: &TraitBehaviour{
				AppliesToWorkloads:  o.Spec.AppliesToWorkloads,
				AppliesToComponents: o.Spec.AppliesToComponents,
				ConflictsWith:       o.Spec.ConflictsWith,
				PodDisruptive:       o.Spec.PodDisruptive,
				ManageWorkload:      o.Spec.ManageWorkload,
				ControlPlaneOnly:    o.Spec.ControlPlaneOnly,
				RevisionEnabled:     o.Spec.RevisionEnabled,
				Stage:               string(o.Spec.Stage),
				WorkloadRefPath:     o.Spec.WorkloadRefPath,
			},
		}
		f.restricted, f.selector = restrictionsOf(nsrestrict.Of(&o))
		return f, nil
	case DefinitionTypePolicy:
		var o v1beta1.PolicyDefinition
		if err := cli.Get(ctx, key, &o); err != nil {
			return nil, err
		}
		f := &definitionFacts{
			summary:     summarize(defType, &o.ObjectMeta, o.Spec.Version, o.Status.LatestRevision),
			template:    cueTemplate(o.Spec.Schematic),
			schematic:   nonCUESchematic(o.Spec.Schematic),
			labels:      o.Labels,
			annotations: o.Annotations,
			revLabel:    oam.LabelPolicyDefinitionName,
			resourceVer: o.ResourceVersion,
		}
		f.restricted, f.selector = restrictionsOf(nsrestrict.Of(&o))
		return f, nil
	case DefinitionTypeWorkflowStep:
		var o v1beta1.WorkflowStepDefinition
		if err := cli.Get(ctx, key, &o); err != nil {
			return nil, err
		}
		f := &definitionFacts{
			summary:     summarize(defType, &o.ObjectMeta, o.Spec.Version, o.Status.LatestRevision),
			template:    cueTemplate(o.Spec.Schematic),
			schematic:   nonCUESchematic(o.Spec.Schematic),
			labels:      o.Labels,
			annotations: o.Annotations,
			revLabel:    oam.LabelWorkflowStepDefinitionName,
			resourceVer: o.ResourceVersion,
		}
		f.restricted, f.selector = restrictionsOf(nsrestrict.Of(&o))
		return f, nil
	}
	return nil, fmt.Errorf("unknown definition type %q", defType)
}

// restrictionsOf returns a definition's namespace restriction: names or
// globs, and a label selector, either of which may be empty.
func restrictionsOf(r *oamcommon.DefinitionRestrictions) ([]string, string) {
	if r == nil {
		return nil, ""
	}
	selector := ""
	if r.NamespaceSelector != nil {
		selector = metav1.FormatLabelSelector(r.NamespaceSelector)
	}
	return r.Namespaces, text(selector)
}

// inheritableTraitFieldsLeftOpen names the attributes a child trait takes from
// its parent: lists and strings it leaves empty, and flags it leaves false,
// which inheritance ORs with the parent's. See appfile.inheritTraitAttributes.
func inheritableTraitFieldsLeftOpen(t *TraitBehaviour) []string {
	var empty []string
	if len(t.AppliesToWorkloads) == 0 {
		empty = append(empty, "appliesToWorkloads")
	}
	if len(t.AppliesToComponents) == 0 {
		empty = append(empty, "appliesToComponents")
	}
	if len(t.ConflictsWith) == 0 {
		empty = append(empty, "conflictsWith")
	}
	if t.WorkloadRefPath == "" {
		empty = append(empty, "workloadRefPath")
	}
	if t.Stage == "" {
		empty = append(empty, "stage")
	}
	if !t.PodDisruptive {
		empty = append(empty, "podDisruptive")
	}
	if !t.ManageWorkload {
		empty = append(empty, "manageWorkload")
	}
	if !t.ControlPlaneOnly {
		empty = append(empty, "controlPlaneOnly")
	}
	if !t.RevisionEnabled {
		empty = append(empty, "revisionEnabled")
	}
	return empty
}

func healthRules(s *oamcommon.Status) HealthRules {
	if s == nil {
		return HealthRules{}
	}
	return HealthRules{HealthPolicy: redactLine(s.HealthPolicy), CustomStatus: redactLine(s.CustomStatus), Details: redactLine(s.Details)}
}

// listDefinitionRevisions returns the newest revisions first, capped, whether
// any were left out, and whether the scan stopped at its bound, in which case
// the newest of those read may not be the newest overall.
func listDefinitionRevisions(ctx context.Context, cli client.Client, facts *definitionFacts) (revs []RevisionSummary, cut, stopped bool, err error) {
	// The API returns revisions in no useful order, so every page up to the
	// scan bound is read before the newest are chosen.
	next := ""
	for {
		var list v1beta1.DefinitionRevisionList
		opts := []client.ListOption{client.InNamespace(facts.summary.Namespace), client.MatchingLabels{facts.revLabel: facts.summary.Name}, client.Limit(int64(maxListItems))}
		if next != "" {
			opts = append(opts, client.Continue(next))
		}
		if err := cli.List(ctx, &list, opts...); err != nil {
			return nil, false, false, err
		}
		// The bound is enforced per item, so the scan stops at exactly
		// maxRevisionsScanned entries, as the warning says.
		for i := range list.Items {
			if len(revs) == maxRevisionsScanned {
				stopped = true
				break
			}
			r := &list.Items[i]
			revs = append(revs, RevisionSummary{Name: r.Name, Revision: r.Spec.Revision, Hash: r.Spec.RevisionHash, CreatedAt: timePtr(r.CreationTimestamp.Time)})
		}
		next = list.Continue
		if !stopped && next != "" && len(revs) >= maxRevisionsScanned {
			stopped = true
		}
		if stopped {
			cut = true
			break
		}
		if next == "" {
			break
		}
	}
	sort.Slice(revs, func(i, j int) bool { return revs[i].Revision > revs[j].Revision })
	if len(revs) > maxRevisionsListed {
		revs, cut = revs[:maxRevisionsListed], true
	}
	return revs, cut, stopped, nil
}

// countConsumers scans Applications in the allowed namespaces for uses of
// the definition. A list failure is reported in the summary, not as a tool
// error, because the rest of the explanation does not depend on it.
func (d *deps) countConsumers(ctx context.Context, cli client.Client, defType, name string) ConsumerSummary {
	sum, _ := d.findConsumerApps(ctx, cli, defType, name, 0)
	return sum
}

// baseType drops a version pin, so webservice@v1 counts as webservice.
func baseType(t string) string {
	if i := strings.Index(t, "@"); i >= 0 {
		return t[:i]
	}
	return t
}

func usesDefinition(app *v1beta1.Application, defType, name string) bool {
	switch defType {
	case DefinitionTypeComponent:
		for _, c := range app.Spec.Components {
			if baseType(c.Type) == name {
				return true
			}
		}
	case DefinitionTypeTrait:
		for _, c := range app.Spec.Components {
			for _, t := range c.Traits {
				if baseType(t.Type) == name {
					return true
				}
			}
		}
	case DefinitionTypePolicy:
		for _, p := range app.Spec.Policies {
			if baseType(p.Type) == name {
				return true
			}
		}
	case DefinitionTypeWorkflowStep:
		if app.Spec.Workflow == nil {
			return false
		}
		for _, s := range app.Spec.Workflow.Steps {
			if baseType(s.Type) == name {
				return true
			}
			for _, sub := range s.SubSteps {
				if baseType(sub.Type) == name {
					return true
				}
			}
		}
	}
	return false
}

func definitionKind(defType string) string {
	switch defType {
	case DefinitionTypeComponent:
		return "ComponentDefinition"
	case DefinitionTypeTrait:
		return "TraitDefinition"
	case DefinitionTypePolicy:
		return "PolicyDefinition"
	case DefinitionTypeWorkflowStep:
		return "WorkflowStepDefinition"
	}
	return defType
}
