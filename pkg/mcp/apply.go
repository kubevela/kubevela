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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Write modes, from least to most strict.
const (
	ModeDirect = "direct"
	ModeGated  = "gated"
	ModeGitOps = "gitops"

	// agentWriteModeKey tightens the mode for a namespace (label) or an
	// Application (annotation). It can only make the mode stricter.
	agentWriteModeKey = "app.oam.dev/agent-write-mode"

	annoInitiator = mcpAnnotationPrefix + "initiator"
	annoDiffToken = mcpAnnotationPrefix + "diff-token"
	annoRisk      = mcpAnnotationPrefix + "risk"

	// maxConfirmResources and maxConfirmFields bound the confirmation text.
	maxConfirmResources = 20
	maxConfirmFields    = 3
)

var modeRank = map[string]int{ModeDirect: 0, ModeGated: 1, ModeGitOps: 2}

// WhoAmIFunc reports the caller's username. Options.WhoAmI lets tests
// supply one; the default is a SelfSubjectReview.
type WhoAmIFunc func(ctx context.Context, cli client.Client) (string, error)

// ApplyInput is what apply_application needs: the document that was
// diffed, the token the diff returned, and the mode the agent asks for.
type ApplyInput struct {
	Application string `json:"application" jsonschema:"The same Application document that was passed to diff_application, byte for byte."`
	Namespace   string `json:"namespace,omitempty" jsonschema:"Namespace when the document has none, as for diff_application."`
	Token       string `json:"token" jsonschema:"The token diff_application returned for this document."`
	Mode        string `json:"mode,omitempty" jsonschema:"Requested write mode: gitops, gated or direct. Default gated, which is applied as gitops: the server does not hold a written change for approval outside the Application's own workflow. Policy may make the mode stricter, never looser."`
}

// ApplyOutput is the structured result of apply_application.
type ApplyOutput struct {
	Application string `json:"application"`
	Namespace   string `json:"namespace"`
	// Mode is the mode actually used after policy.
	Mode string `json:"mode" jsonschema:"The mode actually used after policy: gitops or direct. Report it to the user."`
	// ModeReasons explains every step from the requested mode to Mode.
	ModeReasons []string `json:"modeReasons,omitempty" jsonschema:"Why the mode differs from the one requested, one line per policy that applied."`
	// Applied is true only when the cluster was written.
	Applied bool `json:"applied" jsonschema:"True only when the Application was written to the cluster."`
	// Declined is true when the user declined the confirmation prompt.
	Declined bool `json:"declined,omitempty" jsonschema:"True when the user declined the confirmation prompt; nothing was written."`
	// YAML is the document to commit in gitops mode.
	YAML string `json:"yaml,omitempty" jsonschema:"In gitops mode, the Application to commit to the delivery repository. Nothing was written to the cluster."`
	// ResourceVersion and Generation identify what was written.
	ResourceVersion string `json:"resourceVersion,omitempty" jsonschema:"resourceVersion of the Application as written. Empty when nothing was written."`
	Generation      int64  `json:"generation,omitempty" jsonschema:"Generation of the Application as written. Empty when nothing was written."`
	Risk            Risk   `json:"risk" jsonschema:"Risk class and rules from the diff this token was issued for."`
	// Next is what the agent should do now.
	Next     string   `json:"next" jsonschema:"What to do next, such as open a pull request or poll get_application."`
	Evidence []string `json:"evidence"`
	Meta     Meta     `json:"meta"`
}

func (d *deps) applyApplication(ctx context.Context, req *sdk.CallToolRequest, in ApplyInput) (*sdk.CallToolResult, ApplyOutput, error) {
	out := ApplyOutput{}
	if in.Token == "" {
		return nil, out, fmt.Errorf("token is required: call diff_application on this document first and show the user its result")
	}
	if in.Mode != "" && modeRank[in.Mode] == 0 && in.Mode != ModeDirect {
		return nil, out, fmt.Errorf("unknown mode %q: use gitops, gated or direct", in.Mode)
	}
	app, _, err := d.parsePlanInput(PlanInput{Application: in.Application, Namespace: in.Namespace})
	if err != nil {
		return nil, out, err
	}
	out.Application, out.Namespace = app.Name, app.Namespace
	rec, err := d.checkToken(in.Token, app, in.Application)
	if err != nil {
		return nil, out, err
	}
	out.Risk = rec.risk
	cli := d.f.Client()
	if cli == nil {
		return nil, out, errNoConfig
	}

	live, err := d.checkUnchanged(ctx, cli, app, rec)
	if err != nil {
		return nil, out, err
	}
	out.Evidence = []string{fmt.Sprintf("diff token for %s/%s against %s", app.Namespace, app.Name, rec.base)}

	nsMode, warnings := d.namespaceMode(ctx, cli, app.Namespace)
	liveMode := ""
	if live != nil {
		liveMode = live.Annotations[agentWriteModeKey]
	}
	out.Mode, out.ModeReasons = d.decideMode(in.Mode, app.Namespace, nsMode, liveMode, app.Annotations[agentWriteModeKey], rec.risk.Class)
	out.Meta = d.meta(ctx)
	out.Meta.Warnings = append(out.Meta.Warnings, warnings...)

	if live != nil && isNoop(rec.changeSet, app, live) {
		d.burnToken(in.Token)
		out.Next = "Nothing to apply: the document renders the same objects as the running revision and carries no new labels or annotations. Nothing was written."
		return nil, out, nil
	}

	if out.Mode == ModeGitOps {
		doc, err := gitopsDocument(app)
		if err != nil {
			return nil, out, err
		}
		d.burnToken(in.Token)
		out.YAML = doc
		out.Next = "Commit this YAML to the delivery repository and open a pull request with the change set and risk from diff_application. Nothing was written to the cluster."
		return nil, out, nil
	}

	// Direct: only for a diff rendered with the cluster's own definitions,
	// only into namespaces this server may touch, and only with a
	// confirmation the user answers in their client.
	if rec.localDefinitions > 0 {
		return nil, out, fmt.Errorf("this diff used %d local definitions, which the token does not bind, so its risk class cannot vouch for a direct write; nothing was applied. Use mode gitops, or apply the definitions to the cluster and diff again", rec.localDefinitions)
	}
	if err := directBase(app, live, rec); err != nil {
		return nil, out, err
	}
	for _, ns := range rec.targetNamespaces {
		if err := d.namespaceAllowed(ns); err != nil {
			return nil, out, fmt.Errorf("the Application renders objects into namespace %s, which this server may not write; nothing was applied", ns)
		}
		if !d.directAllowed(ns) {
			return nil, out, fmt.Errorf("the Application renders objects into namespace %s, which is not on this server's direct allowlist; nothing was applied. Use mode gitops", ns)
		}
	}
	if len(rec.clusterScoped) > 0 {
		return nil, out, fmt.Errorf("the Application renders cluster-scoped %s, which belong to no namespace, so the direct allowlist cannot cover them; nothing was applied. Use mode gitops", strings.Join(rec.clusterScoped, ", "))
	}
	if len(rec.unresolvedScope) > 0 {
		return nil, out, fmt.Errorf("the cluster does not say whether %s is namespaced, for example because its CRD is not installed, so the direct allowlist cannot vouch for where it lands; nothing was applied. Use mode gitops", strings.Join(rec.unresolvedScope, " or "))
	}
	if err := d.directPlacement(rec.placement); err != nil {
		return nil, out, err
	}
	if len(rec.unmodelledPolicies) > 0 {
		return nil, out, fmt.Errorf("%s: the controller applies it to the components before deploying them and the diff does not, so it can deploy objects the diff never showed; nothing was applied. Use mode gitops", strings.Join(rec.unmodelledPolicies, "; "))
	}
	if len(rec.adoptingPolicies) > 0 {
		return nil, out, fmt.Errorf("%s: it lets the controller overwrite or share an object that already exists, which the diff shows as an addition, so the diff cannot vouch for what changes; nothing was applied. Use mode gitops", strings.Join(rec.adoptingPolicies, "; "))
	}
	if err := directDeployTimeValues(rec); err != nil {
		return nil, out, err
	}
	if len(rec.opaqueSteps) > 0 {
		return nil, out, fmt.Errorf("the workflow runs %s, whose writes the diff cannot see, so it cannot vouch that they stay inside the direct allowlist; nothing was applied. Use mode gitops", strings.Join(rec.opaqueSteps, ", "))
	}
	if !clientCanElicit(req) {
		return nil, out, fmt.Errorf("direct mode needs a client that can ask the user to confirm (MCP elicitation), and this client cannot; nothing was applied. Use mode gitops instead")
	}
	answer, answered := confirmAnswer(req)
	if !answered {
		// First call: ask through the client. The protocol returns the
		// prompt as an input request and calls again with the answer; the
		// SDK does the same for clients on older protocol versions.
		nonce, err := d.promptNonce(in.Token)
		if err != nil {
			return nil, out, err
		}
		return &sdk.CallToolResult{
			InputRequests: sdk.InputRequestMap{confirmInputKey: &sdk.ElicitParams{
				Message:         confirmationText(app, rec),
				RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			}},
			RequestState: nonce,
		}, out, nil
	}
	if rec.promptNonce == "" || req.Params.RequestState != rec.promptNonce {
		return nil, out, fmt.Errorf("this confirmation does not answer a prompt this server issued for the token; nothing was applied")
	}
	d.burnToken(in.Token)
	if answer.Action != "accept" {
		out.Declined = true
		out.Next = "The user declined in the confirmation prompt. Nothing was written; ask what they want to change."
		return nil, out, nil
	}

	initiator := d.initiator(ctx, cli)
	recheck := func() (*v1beta1.Application, error) {
		fresh, err := d.checkUnchanged(ctx, cli, app, rec)
		if err != nil {
			return nil, err
		}
		if err := directBase(app, fresh, rec); err != nil {
			return nil, err
		}
		return fresh, nil
	}
	written, err := writeApplication(ctx, cli, app, live, recheck, initiator, in.Token, rec.risk.Class)
	if err != nil {
		return nil, out, err
	}
	out.Applied = true
	out.ResourceVersion, out.Generation = written.ResourceVersion, written.Generation
	out.Evidence = append(out.Evidence, fmt.Sprintf("Application %s/%s written as %s, resourceVersion %s", app.Namespace, app.Name, initiator, written.ResourceVersion))
	out.Next = "Poll get_application until the workflow finishes, then report health and endpoints."
	return nil, out, nil
}

// directBase refuses a direct write whose diff was not computed against
// what runs. The confirmation shows the change from the token's base, so a
// base other than the live Application's latest revision, or any revision
// when no Application exists, would write changes the user never saw.
func directBase(app, live *v1beta1.Application, rec diffRecord) error {
	if live == nil {
		if rec.base != baseNew {
			return fmt.Errorf("the diff compared against %s, but Application %s/%s does not exist, so a direct write would create all of it without showing it; nothing was applied. Call diff_application without a revision, or use mode gitops", rec.base, app.Namespace, app.Name)
		}
		return nil
	}
	if want := liveBaseName(live); rec.base != want {
		return fmt.Errorf("the diff compared against %s, but the running revision is %s, so a direct write would also undo changes the diff did not show; nothing was applied. Call diff_application without a revision, or use mode gitops", rec.base, want)
	}
	return nil
}

// directPlacement refuses a direct write whose topology places resources
// where the render does not show them: a namespace off the direct
// allowlist, any other cluster, or a placement that cannot be determined.
func (d *deps) directPlacement(p placement) error {
	if len(p.unknown) > 0 {
		return fmt.Errorf("%s, so where it places resources cannot be determined; nothing was applied. Use mode gitops", strings.Join(p.unknown, "; "))
	}
	if len(p.clusters) > 0 {
		return fmt.Errorf("%s, and a direct write takes no cluster selection, the local cluster included; nothing was applied. Use mode gitops", strings.Join(p.clusters, "; "))
	}
	for _, pn := range p.namespaces {
		if d.namespaceAllowed(pn[1]) != nil || !d.directAllowed(pn[1]) {
			return fmt.Errorf("%s places resources in namespace %s, which is not on this server's direct allowlist; nothing was applied. Use mode gitops", pn[0], pn[1])
		}
	}
	return nil
}

// confirmInputKey names the confirmation in the input request map.
const confirmInputKey = "confirm"

// confirmAnswer returns the user's answer when this call carries one.
func confirmAnswer(req *sdk.CallToolRequest) (*sdk.ElicitResult, bool) {
	if req == nil || req.Params == nil || req.Params.InputResponses == nil {
		return nil, false
	}
	res, ok := req.Params.InputResponses[confirmInputKey].(*sdk.ElicitResult)
	return res, ok && res != nil
}

// promptNonce binds a fresh nonce to the token for the prompt about to be
// shown.
func (d *deps) promptNonce(token string) (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("could not prepare the confirmation prompt: %w", err)
	}
	nonce := hex.EncodeToString(buf)
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.diffs.setNonce(token, nonce) {
		return "", fmt.Errorf("token is unknown or expired: call diff_application again and show the user its result")
	}
	return nonce, nil
}

// burnToken removes a token once it has been used for an outcome.
func (d *deps) burnToken(token string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.diffs.take(token)
}

// checkToken returns the token's record after checking it belongs to this
// exact document. It does not consume the token; a mismatch leaves it
// usable for the right document.
func (d *deps) checkToken(token string, app *v1beta1.Application, document string) (diffRecord, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rec, ok := d.diffs.lookup(token)
	if !ok {
		return diffRecord{}, fmt.Errorf("token is unknown or expired: call diff_application again and show the user its result")
	}
	if rec.appKey != (client.ObjectKey{Namespace: app.Namespace, Name: app.Name}) {
		return diffRecord{}, fmt.Errorf("token was issued for %s, not %s/%s", rec.appKey, app.Namespace, app.Name)
	}
	sum := sha256.Sum256([]byte(document))
	if hex.EncodeToString(sum[:]) != rec.specHash {
		return diffRecord{}, fmt.Errorf("token was issued for a different document: call diff_application on this one and show the user its result")
	}
	return rec, nil
}

// checkUnchanged refuses when the live Application differs from the one
// the diff saw, so a token is never applied to a state it was not computed
// for.
func (d *deps) checkUnchanged(ctx context.Context, cli client.Client, app *v1beta1.Application, rec diffRecord) (*v1beta1.Application, error) {
	live := &v1beta1.Application{}
	err := cli.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: app.Name}, live)
	switch {
	case apierrors.IsNotFound(err):
		if rec.liveExists {
			return nil, fmt.Errorf("application %s/%s was deleted since the diff: call diff_application again", app.Namespace, app.Name)
		}
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("get application %s/%s: %w", app.Namespace, app.Name, err)
	case !rec.liveExists:
		return nil, fmt.Errorf("application %s/%s was created since the diff: call diff_application again", app.Namespace, app.Name)
	case string(live.UID) != rec.liveUID:
		return nil, fmt.Errorf("application %s/%s was deleted and recreated since the diff: call diff_application again", app.Namespace, app.Name)
	case live.Generation != rec.liveGeneration:
		return nil, fmt.Errorf("application %s/%s spec changed since the diff (generation %d, now %d): call diff_application again", app.Namespace, app.Name, rec.liveGeneration, live.Generation)
	case intentMeta(live) != rec.liveMeta:
		return nil, fmt.Errorf("application %s/%s labels or annotations changed since the diff: call diff_application again", app.Namespace, app.Name)
	}
	// Status-only writes by the controller pass. The write that follows
	// carries the resourceVersion read here; writeApplication retries a
	// conflict only after running this check again.
	return live, nil
}

// volatileAnnotations are written by controllers and tools, not by the
// person who owns the Application, so they do not count as a change of
// intent between a diff and an apply.
var volatileAnnotations = []string{
	"oam.dev/kubevela-version",
	"kubectl.kubernetes.io/last-applied-configuration",
	"app.oam.dev/last-applied-configuration",
	"app.oam.dev/last-applied-time",
}

// intentMeta is a stable digest of the labels and annotations a person
// set on an Application.
func intentMeta(app *v1beta1.Application) string {
	keep := func(m map[string]string, skip func(string) bool) []string {
		out := []string{}
		for k, v := range m {
			if !skip(k) {
				out = append(out, k+"="+v)
			}
		}
		sort.Strings(out)
		return out
	}
	labels := keep(app.Labels, func(string) bool { return false })
	annos := keep(app.Annotations, func(k string) bool {
		if strings.HasPrefix(k, mcpAnnotationPrefix) {
			return true
		}
		for _, v := range volatileAnnotations {
			if k == v {
				return true
			}
		}
		return false
	})
	sum := sha256.Sum256([]byte(strings.Join(labels, "\n") + "\x00" + strings.Join(annos, "\n")))
	return hex.EncodeToString(sum[:])
}

// namespaceMode reads the namespace's tightening label. A read failure is a
// warning: the namespace allowlist and the direct allowlist still apply.
func (d *deps) namespaceMode(ctx context.Context, cli client.Client, namespace string) (string, []string) {
	var ns corev1.Namespace
	if err := cli.Get(ctx, client.ObjectKey{Name: namespace}, &ns); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", []string{"namespace write-mode label unavailable: " + redactLine(err.Error())}
	}
	return ns.Labels[agentWriteModeKey], nil
}

// decideMode applies the policy in the KEP: start from the requested mode,
// default gated; direct only on the direct allowlist; namespace label, live
// marker and submitted marker can only tighten; HIGH risk never goes
// direct; and gated falls back to gitops until the controller hold exists.
func (d *deps) decideMode(requested, namespace, nsMode, liveMode, docMode, risk string) (string, []string) {
	mode := requested
	if mode == "" {
		mode = ModeGated
	}
	var reasons []string
	tighten := func(to, why string) {
		if to == "" {
			return
		}
		if _, ok := modeRank[to]; !ok {
			// The owner set a value meant to restrict; a typo must not
			// leave the mode looser than any value they could have meant.
			why = fmt.Sprintf("%s, an unrecognised value %q, which is read as %s", why, to, ModeGitOps)
			to = ModeGitOps
		}
		if modeRank[to] <= modeRank[mode] {
			return
		}
		reasons = append(reasons, fmt.Sprintf("%s to %s: %s", mode, to, why))
		mode = to
	}
	if mode == ModeDirect && !d.directAllowed(namespace) {
		tighten(ModeGated, fmt.Sprintf("namespace %s is not on this server's direct allowlist", namespace))
	}
	tighten(nsMode, fmt.Sprintf("namespace %s is labelled %s=%s", namespace, agentWriteModeKey, nsMode))
	tighten(liveMode, fmt.Sprintf("the live Application is annotated %s=%s", agentWriteModeKey, liveMode))
	tighten(docMode, fmt.Sprintf("the submitted Application is annotated %s=%s", agentWriteModeKey, docMode))
	if risk == RiskHigh {
		tighten(ModeGated, "HIGH risk changes are never applied directly")
	}
	if mode == ModeGated {
		tighten(ModeGitOps, "gated mode needs vela-core to hold the change for approval outside the Application's workflow, which it does not do")
	}
	return mode, reasons
}

// directDeployTimeValues refuses a direct write when the controller decides
// part of what it writes only when it deploys: objects a ref-objects
// component selects or loads, and values the workflow fills in.
func directDeployTimeValues(rec diffRecord) error {
	if len(rec.selectedObjects) > 0 {
		return fmt.Errorf("%s: the controller reads those objects when it deploys and the diff shows only the reference, so it cannot vouch for what is written or where; nothing was applied. Use mode gitops", strings.Join(rec.selectedObjects, "; "))
	}
	if inputs := rec.changeSet.RuntimeInputs; len(inputs) > 0 {
		return fmt.Errorf("%s, and the diff cannot show a value the workflow decides when it runs, so it cannot vouch for what is written or where; nothing was applied. Use mode gitops", strings.Join(inputs, "; "))
	}
	return nil
}

func (d *deps) directAllowed(namespace string) bool {
	for _, ns := range d.opts.DirectNamespaces {
		if ns == namespace {
			return true
		}
	}
	return false
}

// clientCanElicit reports whether the connected client advertised
// elicitation support at initialize.
func clientCanElicit(req *sdk.CallToolRequest) bool {
	if req == nil || req.Session == nil {
		return false
	}
	params := req.Session.InitializeParams()
	return params != nil && params.Capabilities != nil && params.Capabilities.Elicitation != nil
}

// confirmationText is the prompt the user sees. The server writes it from
// the change set it hashed into the token, so a model cannot misdescribe
// the change.
func confirmationText(app *v1beta1.Application, rec diffRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "vela: apply Application %s to %s, direct mode, no approval step\n", oneLine(app.Name), oneLine(app.Namespace))
	resources := byRisk(rec.changeSet)
	for i, rc := range resources {
		if i == maxConfirmResources {
			fmt.Fprintf(&b, "  ... and %d more resources: %s\n", len(resources)-maxConfirmResources, oneLine(kindCounts(resources[maxConfirmResources:])))
			break
		}
		id := oneLine(rc.Kind + " " + objectName(rc.Namespace, rc.Name))
		fmt.Fprintf(&b, "  %s %s\n", rc.Action, id)
		fields := byRelevance(rc)
		for j, f := range fields {
			if j == maxConfirmFields {
				fmt.Fprintf(&b, "    ... and %d more fields\n", len(fields)-maxConfirmFields)
				break
			}
			fmt.Fprintf(&b, "    %s  %s -> %s\n", oneLine(f.Path), oneLine(fmt.Sprint(valueOrNone(f.From))), oneLine(fmt.Sprint(valueOrNone(f.To))))
		}
	}
	if len(resources) == 0 {
		b.WriteString("  no rendered resources change\n")
	}
	cs := rec.changeSet
	for _, line := range []struct {
		names []string
		what  string
	}{
		{cs.ComponentsAdded, "components added"},
		{cs.ComponentsRemoved, "components removed"},
		{cs.ComponentsChanged, "components changed"},
	} {
		if len(line.names) > 0 {
			fmt.Fprintf(&b, "  %s: %s\n", line.what, oneLine(strings.Join(line.names, ", ")))
		}
	}
	if len(cs.PoliciesChanged) > 0 {
		what := "policies changed"
		if cs.NewApplication {
			what = "policies added"
		}
		fmt.Fprintf(&b, "  %s: %s\n", what, oneLine(strings.Join(policyLabels(app, cs.PoliciesChanged), ", ")))
	}
	if len(cs.OwnershipPolicies) > 0 {
		fmt.Fprintf(&b, "  ownership policies: %s\n", oneLine(strings.Join(cs.OwnershipPolicies, ", ")))
	}
	if len(cs.RuntimeInputs) > 0 {
		fmt.Fprintf(&b, "  set when the workflow runs, not shown above: %s\n", oneLine(strings.Join(cs.RuntimeInputs, "; ")))
	}
	for _, flag := range []struct {
		set  bool
		what string
	}{
		{cs.PlacementChanged, "placement changes"},
		{cs.WorkflowChanged, "the workflow changes"},
		{cs.GateRemoved, "an approval step is removed"},
		{cs.SourcesChanged, "the sources change"},
	} {
		if flag.set {
			fmt.Fprintf(&b, "  %s\n", flag.what)
		}
	}
	rules := make([]string, 0, len(rec.risk.Rules))
	for _, r := range rec.risk.Rules {
		rules = append(rules, r.Rule)
	}
	if len(rules) == 0 {
		fmt.Fprintf(&b, "  Risk %s: no rendered resource changes; only the Application's own labels or annotations change\n", rec.risk.Class)
	} else {
		fmt.Fprintf(&b, "  Risk %s: %s\n", rec.risk.Class, strings.Join(uniq(rules), ", "))
	}
	fmt.Fprintf(&b, "  Base %s. Token valid for %s more.", oneLine(rec.base), time.Until(rec.createdAt.Add(diffTokenTTL)).Round(time.Minute))
	return redactLine(b.String())
}

// policyLabels names each policy with the type the document gives it, so
// the user sees what kind of policy is added or changed.
func policyLabels(app *v1beta1.Application, names []string) []string {
	// names are the change set's display names, so the policies are keyed
	// the same way.
	declared := make([]string, 0, len(app.Spec.Policies))
	for _, p := range app.Spec.Policies {
		declared = append(declared, p.Name)
	}
	dn := displayNames(declared)
	types := map[string]string{}
	for _, p := range app.Spec.Policies {
		types[dn[p.Name]] = ident(p.Type)
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if t, ok := types[n]; ok {
			out = append(out, n+" ("+t+")")
			continue
		}
		out = append(out, n)
	}
	return out
}

// maxConfirmValue caps one interpolated value in the prompt.
const maxConfirmValue = 120

// oneLine renders document text for the line-oriented prompt: line breaks
// and tabs are shown escaped, so nothing a document says can start a line
// of its own or imitate the server's summary lines, and it is capped.
func oneLine(s string) string {
	// Unicode line and paragraph separators break a line too; NEL (U+0085)
	// is a C1 control, which sanitize already strips.
	s = strings.NewReplacer("\r", `\r`, "\n", `\n`, "\t", `\t`, "\U00002028", `\u2028`, "\U00002029", `\u2029`).Replace(sanitize(s))
	if len(s) <= maxConfirmValue {
		return s
	}
	n := maxConfirmValue
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

// byRelevance orders a resource's changed fields for the prompt: by the
// class the classifier gives each, highest first, then fields of the spec
// before metadata at any depth (a pod template's too), so changes to labels
// or annotations, which a submitter can add for free, never push a change
// that matters out of the few lines shown. A new object lists the fields it
// sets, other than its kind and name, which its line already shows.
func byRelevance(rc ResourceChange) []FieldChange {
	fields := append([]FieldChange{}, rc.Fields...)
	if rc.Action == ActionAdd {
		fields = fields[:0]
		for _, f := range rc.examined {
			switch f.Path {
			case "apiVersion", "kind", "metadata.name", "metadata.namespace":
				continue
			}
			fields = append(fields, f)
		}
	}
	id := rc.Kind + " " + rc.Name
	rank := make(map[string]int, len(fields))
	for _, f := range fields {
		r := 0
		classifyField(func(rule, class, _ string) {
			// Nothing on a new object is replaced.
			if rc.Action == ActionAdd && rule == "replace" {
				return
			}
			if riskRank[class] > r {
				r = riskRank[class]
			}
		}, id, rc.APIVersion, rc.Kind, f)
		rank[f.Path] = r
	}
	sort.SliceStable(fields, func(i, j int) bool {
		ri, rj := rank[fields[i].Path], rank[fields[j].Path]
		if ri != rj {
			return ri > rj
		}
		mi, mj := metadataPath(fields[i].Path), metadataPath(fields[j].Path)
		return !mi && mj
	})
	return fields
}

// metadataPath reports a path under an object's metadata or under the
// metadata of an object it embeds, such as a pod template.
func metadataPath(p string) bool {
	return strings.HasPrefix(p, "metadata.") || strings.Contains(p, ".metadata.")
}

// actionRank orders actions in the prompt: deletions, then changes, then
// additions.
var actionRank = map[string]int{ActionRemove: 2, ActionModify: 1, ActionAdd: 0}

// byRisk orders the change set's resources for the prompt: by the class the
// classifier gives each on its own, highest first, then by action, so a
// risky change is never pushed past the cap by many harmless ones. Ties keep
// the change set's order.
func byRisk(cs ChangeSet) []ResourceChange {
	out := append([]ResourceChange{}, cs.Resources...)
	rank := make([]int, len(out))
	for i := range out {
		r := classify(ChangeSet{NewApplication: cs.NewApplication, Resources: out[i : i+1]})
		rank[i] = riskRank[r.Class]*len(actionRank) + actionRank[out[i].Action]
	}
	idx := make([]int, len(out))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return rank[idx[a]] > rank[idx[b]] })
	sorted := make([]ResourceChange, len(out))
	for i, j := range idx {
		sorted[i] = out[j]
	}
	return sorted
}

// kindCounts summarises resources as counts per action and kind, in the
// order each first appears.
func kindCounts(rcs []ResourceChange) string {
	var order []string
	counts := map[string]int{}
	for _, rc := range rcs {
		k := rc.Action + " " + rc.Kind
		if counts[k] == 0 {
			order = append(order, k)
		}
		counts[k]++
	}
	parts := make([]string, len(order))
	for i, k := range order {
		parts[i] = fmt.Sprintf("%d %s", counts[k], k)
	}
	return strings.Join(parts, ", ")
}

func valueOrNone(v any) any {
	if v == nil {
		return "(none)"
	}
	return v
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// gitopsDocument renders the Application to commit: the submitted spec and
// metadata, with no status and no server-owned annotations.
func gitopsDocument(app *v1beta1.Application) (string, error) {
	doc := &v1beta1.Application{}
	doc.APIVersion = v1beta1.SchemeGroupVersion.String()
	doc.Kind = v1beta1.ApplicationKind
	doc.Name, doc.Namespace = app.Name, app.Namespace
	doc.Labels = app.Labels
	doc.Annotations = intentAnnotations(app.Annotations)
	doc.Spec = app.Spec
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("render gitops document: %w", err)
	}
	lines := []string{}
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(l) == "creationTimestamp: null" || strings.HasPrefix(l, "status:") {
			continue
		}
		lines = append(lines, l)
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n", nil
}

// intentAnnotations drops what controllers, tools and this server write,
// so a document copied from a live object does not commit their records.
func intentAnnotations(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := map[string]string{}
	for k, v := range in {
		if strings.HasPrefix(k, mcpAnnotationPrefix) || slices.Contains(volatileAnnotations, k) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// writeApplication creates a new Application or updates the live one with
// the submitted spec. The update carries the live resourceVersion the diff
// saw, so a change that lands between the check and the write is a
// conflict, never an overwrite. Annotations the live object has and the
// document does not are kept; server-owned ones are replaced.
func writeApplication(ctx context.Context, cli client.Client, app, live *v1beta1.Application, recheck func() (*v1beta1.Application, error), initiator, token, risk string) (*v1beta1.Application, error) {
	stamp := func(annos map[string]string) map[string]string {
		if annos == nil {
			annos = map[string]string{}
		}
		for k := range annos {
			if strings.HasPrefix(k, mcpAnnotationPrefix) {
				delete(annos, k)
			}
		}
		annos[annoInitiator] = initiator
		annos[annoDiffToken] = token
		annos[annoRisk] = risk
		annos[oam.AnnotationFilterAnnotationKeys] = withFilteredKeys(annos[oam.AnnotationFilterAnnotationKeys], annoInitiator, annoDiffToken, annoRisk)
		return annos
	}
	if live == nil {
		obj := app.DeepCopy()
		obj.ResourceVersion = ""
		obj.Status = v1beta1.Application{}.Status
		obj.Annotations = stamp(obj.Annotations)
		if err := cli.Create(ctx, obj); err != nil {
			if apierrors.IsAlreadyExists(err) {
				return nil, fmt.Errorf("application %s/%s was created while applying; nothing was written: call diff_application again", app.Namespace, app.Name)
			}
			return nil, fmt.Errorf("create application %s/%s: %w", app.Namespace, app.Name, err)
		}
		return obj, nil
	}
	// A status write by the controller between the check and the update
	// moves the resourceVersion without changing intent. Retry those
	// conflicts, re-running every precondition against a fresh read first.
	var obj *v1beta1.Application
	var stale error
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if obj != nil {
			fresh, err := recheck()
			if err != nil {
				stale = err
				return err
			}
			live = fresh
		}
		var err error
		if obj, err = updatedApplication(app, live, stamp); err != nil {
			return err
		}
		return cli.Update(ctx, obj)
	})
	switch {
	case stale != nil:
		return nil, stale
	case apierrors.IsConflict(err):
		return nil, fmt.Errorf("application %s/%s kept changing while applying; nothing was written: call diff_application again", app.Namespace, app.Name)
	case err != nil:
		return nil, fmt.Errorf("update application %s/%s: %w", app.Namespace, app.Name, err)
	}
	return obj, nil
}

// updatedApplication is live with the document's spec, labels and
// annotations merged in and the apply markers stamped.
func updatedApplication(app, live *v1beta1.Application, stamp func(map[string]string) map[string]string) (*v1beta1.Application, error) {
	obj := live.DeepCopy()
	obj.Spec = app.Spec
	if obj.Labels == nil {
		obj.Labels = map[string]string{}
	}
	for k, v := range app.Labels {
		obj.Labels[k] = v
	}
	merged := map[string]string{}
	for k, v := range live.Annotations {
		merged[k] = v
	}
	for k, v := range app.Annotations {
		merged[k] = v
	}
	obj.Annotations = stamp(merged)
	if _, ok := obj.Annotations[kubectlLastApplied]; ok {
		cfg, err := kubectlAppliedConfig(app)
		if err != nil {
			return nil, err
		}
		obj.Annotations[kubectlLastApplied] = cfg
	}
	return obj, nil
}

// kubectlLastApplied is where kubectl apply keeps the configuration it
// applied, which its next three-way merge starts from.
const kubectlLastApplied = "kubectl.kubernetes.io/last-applied-configuration"

// kubectlAppliedConfig is the record kubectl apply would have written for
// this document. When an Application was created with kubectl apply and is
// then written here, leaving the old record would make the next kubectl
// apply merge against a configuration that is no longer the live intent.
func kubectlAppliedConfig(app *v1beta1.Application) (string, error) {
	annos := map[string]string{}
	for k, v := range app.Annotations {
		if k != kubectlLastApplied {
			annos[k] = v
		}
	}
	meta := map[string]any{"name": app.Name, "namespace": app.Namespace, "annotations": annos}
	if len(app.Labels) > 0 {
		meta["labels"] = app.Labels
	}
	raw, err := json.Marshal(map[string]any{
		"apiVersion": v1beta1.SchemeGroupVersion.String(),
		"kind":       v1beta1.ApplicationKind,
		"metadata":   meta,
		"spec":       app.Spec,
	})
	if err != nil {
		return "", fmt.Errorf("record the applied configuration: %w", err)
	}
	return string(raw) + "\n", nil
}

// isNoop reports whether applying the document would change nothing: no
// rendered resource, component, policy, placement or workflow change, and
// every label and annotation it sets already present on the live object.
func isNoop(cs ChangeSet, app, live *v1beta1.Application) bool {
	if len(cs.Resources) > 0 || len(cs.ComponentsAdded) > 0 || len(cs.ComponentsRemoved) > 0 || len(cs.ComponentsChanged) > 0 ||
		len(cs.PoliciesChanged) > 0 || cs.PlacementChanged || cs.GateRemoved || cs.WorkflowChanged || cs.SourcesChanged {
		return false
	}
	for k, v := range app.Labels {
		if live.Labels[k] != v {
			return false
		}
	}
	for k, v := range app.Annotations {
		if k == kubectlLastApplied {
			continue
		}
		if live.Annotations[k] != v {
			return false
		}
	}
	return true
}

// withFilteredKeys adds keys to a filter.oam.dev/annotation-keys value,
// keeping the user's entries and their order. KubeVela copies an
// Application's annotations onto every resource it renders unless they are
// listed there, and the server's records belong on the Application only.
func withFilteredKeys(current string, keys ...string) string {
	out := []string{}
	seen := map[string]bool{}
	for _, k := range append(strings.Split(current, ","), keys...) {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return strings.Join(out, ",")
}

// initiator names who applied the change, for the record on the object.
func (d *deps) initiator(ctx context.Context, cli client.Client) string {
	name, err := d.opts.WhoAmI(ctx, cli)
	if err != nil || name == "" {
		return "unknown"
	}
	return name
}

// selfSubjectReview is the default WhoAmIFunc, the same check as
// kubectl auth whoami.
func selfSubjectReview(ctx context.Context, cli client.Client) (string, error) {
	review := &authenticationv1.SelfSubjectReview{}
	if err := cli.Create(ctx, review); err != nil {
		return "", err
	}
	if review.Status.UserInfo.Username == "" {
		return "", errors.New("empty username")
	}
	return review.Status.UserInfo.Username, nil
}
