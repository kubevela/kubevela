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

package health

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/parser"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kstatus "sigs.k8s.io/cli-utils/pkg/kstatus/status"
)

const (
	// KStatusField is the healthPolicy field that judges a definition's
	// outputs with kstatus.
	KStatusField = "kstatus"
	// KStatusOutputName is how the main output is named in messages and in
	// an exclude entry's output.
	KStatusOutputName = "output"

	noReadinessSignal = "no readiness signal yet"
)

// KStatusPolicy is the kstatus block of a health policy.
type KStatusPolicy struct {
	// Enabled switches kstatus on. Nothing else in the block does.
	Enabled bool `json:"enabled"`
	// Strict calls a kind kstatus has no rules for healthy only on positive
	// evidence: Ready=True, Established=True, or an observed generation that
	// has caught up.
	Strict bool `json:"strict,omitempty"`
	// Exclude names outputs or objects that are not checked.
	Exclude []KStatusExclude `json:"exclude,omitempty"`
}

// KStatusExclude matches an output when every field it sets matches.
type KStatusExclude struct {
	Output string `json:"output,omitempty"`
	Group  string `json:"group,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name,omitempty"`
}

// KStatusResult is kstatus's reading of one output.
type KStatusResult struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

// kstatusVerdict is one chain level's kstatus check.
type kstatusVerdict struct {
	healthy bool
	// message is "<output> (<Kind>/<name>): <why>" for the first unhealthy
	// output.
	message string
	// exposed is what customStatus and details read as context.status.kstatus.
	exposed map[string]interface{}
}

// decodeKStatus reads a kstatus block strictly: a typo must not silently mean
// off. The block's own defaults apply to anything it leaves out.
func decodeKStatus(raw []byte) (*KStatusPolicy, error) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%s must be a block such as {enabled: true}, not %s", KStatusField, string(trimmed))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p KStatusPolicy
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("%s: %s", KStatusField, strings.TrimPrefix(err.Error(), "json: "))
	}
	for i, e := range p.Exclude {
		if e == (KStatusExclude{}) {
			return nil, fmt.Errorf("%s.exclude[%d] matches on nothing; set output, or group, kind and name", KStatusField, i)
		}
	}
	return &p, nil
}

// kstatusChain evaluates the kstatus block of every level of a chain, in the
// chain's order. A level with no enabled block has a nil verdict.
//
// It runs before details, so a block can read parameter and the outputs but
// not context.status. A policy that does not compile has no verdict here; the
// health evaluation reports it.
func kstatusChain(templateContext map[string]interface{}, snippets []Snippets, parameter interface{}) ([]*kstatusVerdict, error) {
	verdicts := make([]*kstatusVerdict, len(snippets))
	var runtimeContextBuff string
	for i, s := range snippets {
		if !strings.Contains(s.Health, KStatusField) {
			continue
		}
		if runtimeContextBuff == "" {
			buff, err := formatRuntimeContext(templateContext, parameter)
			if err != nil {
				return nil, err
			}
			runtimeContextBuff = buff
		}
		policy, err := kstatusBlockOf(runtimeContextBuff, s.Health)
		if err != nil {
			verdicts[i] = &kstatusVerdict{message: err.Error()}
			continue
		}
		if policy == nil || !policy.Enabled {
			continue
		}
		verdicts[i] = judge(templateContext, policy)
	}
	return verdicts, nil
}

// kstatusBlockOf evaluates a policy for its kstatus block, nil when it has
// none.
func kstatusBlockOf(runtimeContextBuff, policy string) (*KStatusPolicy, error) {
	own := stripDirectives(policy)
	if strings.Contains(own, SuperField) {
		// The verdict $super carries is not known yet, and the block does
		// not need it.
		own = withSuper(own, SuperField+": _\n")
	}
	val := cuecontext.New().CompileString(own + "\n" + runtimeContextBuff)
	if val.Err() != nil {
		//nolint:nilerr // the health evaluation reports it, deliberately not twice
		return nil, nil
	}
	block := val.LookupPath(value.FieldPath(KStatusField))
	if !block.Exists() {
		return nil, nil
	}
	if err := block.Validate(cue.Concrete(true)); err != nil {
		return nil, fmt.Errorf("%s: %w", KStatusField, err)
	}
	raw, err := block.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", KStatusField, err)
	}
	return decodeKStatus(raw)
}

// judge runs kstatus over the output and every outputs entry the policy does
// not exclude.
func judge(templateContext map[string]interface{}, policy *KStatusPolicy) *kstatusVerdict {
	v := &kstatusVerdict{healthy: true, exposed: map[string]interface{}{}}
	record := func(name string, obj map[string]interface{}) KStatusResult {
		res := readKStatus(obj, policy.Strict)
		if res.Status != string(kstatus.CurrentStatus) && v.healthy {
			v.healthy = false
			v.message = outputLabel(name, obj) + ": " + res.Message
		}
		return res
	}

	if obj, ok := templateContext[KStatusOutputName].(map[string]interface{}); ok && !policy.excludes(KStatusOutputName, obj) {
		v.exposed[KStatusOutputName] = record(KStatusOutputName, obj).asMap()
	}
	outputs, _ := templateContext["outputs"].(map[string]interface{})
	names := make([]string, 0, len(outputs))
	for name := range outputs {
		names = append(names, name)
	}
	sort.Strings(names)
	exposedOutputs := map[string]interface{}{}
	for _, name := range names {
		obj, ok := outputs[name].(map[string]interface{})
		if !ok || policy.excludes(name, obj) {
			continue
		}
		exposedOutputs[name] = record(name, obj).asMap()
	}
	v.exposed["outputs"] = exposedOutputs
	return v
}

// outputLabel names an output in a message by its output name and the object
// it holds, since an output name such as objects-3 is only a list position.
func outputLabel(output string, obj map[string]interface{}) string {
	u := unstructured.Unstructured{Object: obj}
	if u.GetKind() == "" || u.GetName() == "" {
		return output
	}
	return output + " (" + u.GetKind() + "/" + u.GetName() + ")"
}

func (r KStatusResult) asMap() map[string]interface{} {
	return map[string]interface{}{"status": r.Status, "message": r.Message}
}

func (p *KStatusPolicy) excludes(output string, obj map[string]interface{}) bool {
	u := unstructured.Unstructured{Object: obj}
	gvk := u.GroupVersionKind()
	for _, e := range p.Exclude {
		if (e.Output == "" || e.Output == output) &&
			(e.Group == "" || e.Group == gvk.Group) &&
			(e.Kind == "" || e.Kind == gvk.Kind) &&
			(e.Name == "" || e.Name == u.GetName()) {
			return true
		}
	}
	return false
}

// readKStatus is kstatus's reading of one object, with strict applied. An
// object kstatus cannot read is Unknown, with the error as the message.
func readKStatus(obj map[string]interface{}, strict bool) KStatusResult {
	u := &unstructured.Unstructured{Object: obj}
	res, err := kstatus.Compute(u)
	if err != nil {
		return KStatusResult{Status: string(kstatus.UnknownStatus), Message: err.Error()}
	}
	if res.Status == kstatus.CurrentStatus {
		if status, message, ok := establishedCondition(u); ok && status != "True" {
			msg := "Established is " + status
			if message != "" {
				msg += ": " + message
			}
			return KStatusResult{Status: string(kstatus.InProgressStatus), Message: msg}
		}
	}
	if strict && res.Status == kstatus.CurrentStatus && kstatus.GetLegacyConditionsFn(u) == nil && !readinessEvidence(u) {
		return KStatusResult{Status: string(kstatus.InProgressStatus), Message: noReadinessSignal}
	}
	return KStatusResult{Status: string(res.Status), Message: res.Message}
}

// establishedCondition is the object's Established condition, if it has one.
// An object carrying it, such as a Crossplane CompositeResourceDefinition, is
// not ready until it is True, the signal kstatus already reads for a CRD.
func establishedCondition(u *unstructured.Unstructured) (status, message string, ok bool) {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, isMap := c.(map[string]interface{})
		if isMap && m["type"] == "Established" {
			status, _ = m["status"].(string)
			message, _ = m["message"].(string)
			return status, message, true
		}
	}
	return "", "", false
}

// readinessEvidence reports whether a kind kstatus has no rules for says it is
// ready: Ready=True, Established=True, or an observed generation equal to its
// generation.
// Reconciling and Stalled are already ruled out by kstatus reading it Current.
func readinessEvidence(u *unstructured.Unstructured) bool {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]interface{})
		if ok && (m["type"] == "Ready" || m["type"] == "Established") && m["status"] == "True" {
			return true
		}
	}
	observed, found, err := unstructured.NestedInt64(u.Object, "status", "observedGeneration")
	return found && err == nil && observed == u.GetGeneration()
}

// kstatusMessage is the message of the kstatus check that counts for the
// chain's verdict, root first as health composes: a level that replaces its
// parent's health drops the parent's message with it, and the nearest level
// whose check fails speaks.
func kstatusMessage(snippets []Snippets, verdicts []*kstatusVerdict) string {
	message := ""
	for i := len(snippets) - 1; i >= 0; i-- {
		if strings.TrimSpace(snippets[i].Health) != "" && !inherits(snippets[i].Health) {
			message = ""
		}
		if v := verdicts[i]; v != nil && !v.healthy {
			message = v.message
		}
	}
	return message
}

// kstatusExposed is what customStatus and details read as
// context.status.kstatus: the results of the nearest level that checks.
func kstatusExposed(verdicts []*kstatusVerdict) map[string]interface{} {
	for _, v := range verdicts {
		if v != nil && v.exposed != nil {
			return v.exposed
		}
	}
	return nil
}

// ValidateKStatusPolicy checks the kstatus blocks a health policy writes out
// literally, so a definition with a typo in one is refused on apply. A block
// built from a parameter is checked when it is evaluated. A policy that does
// not parse is left to the template check.
func ValidateKStatusPolicy(policy string) error {
	if !strings.Contains(policy, KStatusField) {
		return nil
	}
	file, err := parser.ParseFile("healthPolicy", policy)
	if err != nil {
		//nolint:nilerr // the template check reports it, deliberately not twice
		return nil
	}
	var found error
	ast.Walk(file, func(n ast.Node) bool {
		if found != nil {
			return false
		}
		field, ok := n.(*ast.Field)
		if !ok {
			return true
		}
		if labelOf(field.Label) != KStatusField {
			// Only a kstatus at the policy's top level, or inside an if
			// there, is the block; deeper fields are something else.
			_, isStruct := field.Value.(*ast.StructLit)
			return !isStruct
		}
		found = validateLiteralBlock(field.Value)
		return false
	}, nil)
	return found
}

// validateLiteralBlock decodes a kstatus value written as a literal. A value
// that refers to anything is left for evaluation.
func validateLiteralBlock(expr ast.Expr) error {
	val := cuecontext.New().BuildExpr(expr)
	if val.Err() != nil || val.Validate(cue.Concrete(true)) != nil {
		//nolint:nilerr // not a literal, so it is checked when evaluated
		return nil
	}
	raw, err := val.MarshalJSON()
	if err != nil {
		//nolint:nilerr // not a literal, so it is checked when evaluated
		return nil
	}
	_, err = decodeKStatus(raw)
	return err
}
