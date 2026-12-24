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
	"encoding/json"
	goerrors "errors"
	"maps"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	"github.com/pkg/errors"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

const (
	CustomMessage  = "message"
	IsHealthPolicy = "isHealth"
)

type StatusRequest struct {
	Health    string
	Custom    string
	Details   string
	Parameter map[string]interface{}
	// Ancestors are the status snippets of the definitions this one extends,
	// nearest parent first. A definition that extends nothing has none, and
	// composes with nobody.
	Ancestors []Snippets
}

// chain is this definition's snippets followed by its ancestors', which is the
// order composition walks.
func (r *StatusRequest) chain() []Snippets {
	return append([]Snippets{{Health: r.Health, Custom: r.Custom, Details: r.Details}}, r.Ancestors...)
}

type StatusResult struct {
	Healthy bool              `json:"healthy"`
	Message string            `json:"message,omitempty"`
	Details map[string]string `json:"details,omitempty"`
}

// tooDeepError is a snippet refused before it is compiled because it nests
// deeper than nesting.MaxDepth.
type tooDeepError struct{ err error }

func (e *tooDeepError) Error() string { return e.err.Error() }
func (e *tooDeepError) Unwrap() error { return e.err }

// checkDepth refuses a snippet the controller is about to compile when it nests
// deeper than nesting.MaxDepth: CUE's parser recurses once per level, and a
// definition stored before admission checked its depth must not overflow the
// controller's stack, which no recover catches. field names the snippet.
func checkDepth(field, src string) error {
	if err := nesting.CheckField(field, src); err != nil {
		return &tooDeepError{err: err}
	}
	return nil
}

func CheckHealth(templateContext map[string]interface{}, healthPolicyTemplate string, parameter interface{}) (bool, error) {
	if healthPolicyTemplate == "" {
		return true, nil
	}
	if err := checkDepth("healthPolicy", healthPolicyTemplate); err != nil {
		return false, err
	}
	runtimeContextBuff, err := formatRuntimeContext(templateContext, parameter)
	if err != nil {
		return false, err
	}
	return checkHealthWith(runtimeContextBuff, healthPolicyTemplate)
}

// checkHealthWith evaluates one policy against an already-formatted runtime
// context, so a chain marshals the rendered workload once rather than per level.
func checkHealthWith(runtimeContextBuff, healthPolicyTemplate string) (bool, error) {
	var buff = healthPolicyTemplate + "\n" + runtimeContextBuff

	val := cuecontext.New().CompileString(buff)
	if val.Err() != nil {
		klog.Errorf("CUE compilation error: %v", val.Err())
		return false, errors.WithMessage(val.Err(), "compile health template")
	}

	return isHealthOf(val)
}

// isHealthOf reads a compiled policy's isHealth.
func isHealthOf(val cue.Value) (bool, error) {
	healthy, err := val.LookupPath(value.FieldPath(IsHealthPolicy)).Bool()
	if err != nil {
		klog.Errorf("Health evaluation error: %v", err)
		return false, errors.WithMessage(err, "evaluate health status")
	}
	klog.V(4).Infof("Health check result: %v", healthy)
	return healthy, nil
}

// GetStatus evaluates the health, message and details of the objects in
// templateContext. A result is remembered and reused for the same input, while
// there is room for it; an evaluation that failed is always run again.
// templateContext itself is left as it was.
func GetStatus(templateContext map[string]interface{}, request *StatusRequest) (*StatusResult, error) {
	key, ok := resultKeyOf(templateContext, request)
	if !ok {
		return evaluateStatus(contextCopy(templateContext), request)
	}
	if result, ok := results.get(key); ok {
		return result, nil
	}
	result, err := evaluateStatus(contextCopy(templateContext), request)
	if err == nil {
		results.add(key, result)
	}
	return result, err
}

// contextCopy is templateContext for an evaluation to write its status to, so
// the caller's is the same whether or not the result was remembered.
func contextCopy(templateContext map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(templateContext)+1)
	maps.Copy(out, templateContext)
	if status, ok := out["status"].(map[string]interface{}); ok {
		out["status"] = maps.Clone(status)
	}
	return out
}

// evaluateStatus is GetStatus without the cache. It writes what the snippets
// read back to templateContext's status.
func evaluateStatus(templateContext map[string]interface{}, request *StatusRequest) (*StatusResult, error) {
	results.evaluated()
	if templateContext["status"] == nil {
		templateContext["status"] = make(map[string]interface{})
	}

	// kstatus is read first, so customStatus and details can read its results.
	verdicts, kstatusErr := kstatusChain(templateContext, request.chain(), request.Parameter)
	if kstatusErr != nil {
		klog.Warningf("failed to check kstatus: %v", kstatusErr)
	}
	if exposed := kstatusExposed(verdicts); exposed != nil {
		if statusMap, ok := templateContext["status"].(map[string]interface{}); ok {
			statusMap[KStatusField] = exposed
		}
	}

	templateContext, statusMap, mapErr := getStatusMap(templateContext, detailsChain(request.chain()), request.Parameter)
	if mapErr != nil {
		klog.Warningf("failed to get status map: %v", mapErr)
	}

	healthy, healthErr := checkHealthChain(templateContext, request.chain(), request.Parameter, verdicts...)
	if healthErr != nil {
		klog.Warningf("failed to check health: %v", healthErr)
	}

	if statusMap, ok := templateContext["status"].(map[string]interface{}); ok {
		statusMap["healthy"] = healthy
	} else {
		klog.Warningf("templateContext['status'] is not a map[string]interface{}, cannot set healthy field")
	}

	message, msgErr := statusMessageChain(templateContext, request.chain(), request.Parameter)
	if msgErr != nil {
		klog.Warningf("failed to get status message: %v", msgErr)
	}
	if message == "" && !healthy && len(verdicts) > 0 {
		message = kstatusMessage(request.chain(), verdicts)
	}
	// A snippet refused for its depth says so in the status, where the
	// definition's author sees it, rather than only in the log.
	var deep *tooDeepError
	if message == "" && goerrors.As(goerrors.Join(healthErr, msgErr, mapErr), &deep) {
		message = deep.Error()
	}

	return &StatusResult{
		Healthy: healthy,
		Message: message,
		Details: statusMap,
	}, goerrors.Join(kstatusErr, mapErr, healthErr, msgErr)
}

func getStatusMessage(templateContext map[string]interface{}, customStatusTemplate string, parameter interface{}) (string, error) {
	if customStatusTemplate == "" {
		return "", nil
	}
	runtimeContextBuff, err := formatRuntimeContext(templateContext, parameter)
	if err != nil {
		return "", err
	}
	return statusMessageWith(runtimeContextBuff, customStatusTemplate)
}

// statusMessageWith is getStatusMessage against an already-formatted context.
func statusMessageWith(runtimeContextBuff, customStatusTemplate string) (string, error) {
	var buff = customStatusTemplate + "\n" + runtimeContextBuff

	val := cuecontext.New().CompileString(buff)
	if val.Err() != nil {
		return "", errors.WithMessage(val.Err(), "compile status template")
	}
	message, err := val.LookupPath(value.FieldPath(CustomMessage)).String()
	if err != nil {
		return "", errors.WithMessage(err, "evaluate customStatus.message")
	}
	return message, nil
}

func getStatusMap(templateContext map[string]interface{}, statusFields string, parameter interface{}) (map[string]interface{}, map[string]string, error) {
	status := make(map[string]string)

	if templateContext["status"] == nil {
		templateContext["status"] = make(map[string]interface{})
	}

	if statusFields == "" {
		return templateContext, status, nil
	}
	// Refused before it is compiled (checkDepth).
	if err := checkDepth("details", statusFields); err != nil {
		return templateContext, nil, err
	}

	runtimeContextBuff, err := formatRuntimeContext(templateContext, parameter)
	if err != nil {
		return templateContext, status, errors.WithMessage(err, "format runtime context")
	}
	cueCtx := cuecontext.New()

	var contextLabels []string
	contextVal := cueCtx.CompileString(runtimeContextBuff)
	iter, err := contextVal.Fields(cue.All())
	if err != nil {
		return templateContext, nil, errors.WithMessage(err, "get context fields")
	}
	for iter.Next() {
		contextLabels = append(contextLabels, util.GetIteratorLabel(*iter))
	}

	cueBuffer := statusFields + "\n" + runtimeContextBuff
	val := cueCtx.CompileString(cueBuffer)
	if val.Err() != nil {
		return templateContext, nil, errors.WithMessage(val.Err(), "compile status fields template")
	}
	iter, err = val.Fields()
	if err != nil {
		return templateContext, nil, errors.WithMessage(err, "get status fields")
	}

	detailsMap := make(map[string]interface{})

outer:
	for iter.Next() {
		label := util.GetIteratorLabel(*iter)

		if len(label) >= 32 {
			klog.Warningf("status.details field label %s is too long, skipping", label)
			continue // Skip labels that are too long
		}

		if slices.Contains(contextLabels, label) {
			continue // Skip fields that are already in the context
		}

		v := iter.Value()

		// Check if field should be excluded via attributes
		shouldExclude := false
		for _, a := range v.Attributes(cue.FieldAttr) {
			if a.Name() == "local" || a.Name() == "private" {
				shouldExclude = true
				break
			}
		}

		// For $ fields, include in context but not in status map
		if strings.HasPrefix(label, "$") {
			if err = v.Value().Validate(cue.Concrete(true)); err == nil {
				var nonStringValue interface{}
				if err := v.Value().Decode(&nonStringValue); err == nil {
					detailsMap[label] = nonStringValue
				}
			}
			continue // Skip adding to status map
		}

		// Skip excluded fields entirely
		if shouldExclude {
			continue outer
		}

		if err = v.Value().Validate(cue.Concrete(true)); err == nil {
			var nonStringValue interface{}
			if err := v.Value().Decode(&nonStringValue); err == nil {
				detailsMap[label] = nonStringValue
			}

			if v.Value().IncompleteKind() == cue.StringKind {
				status[label], _ = v.Value().String()
				continue
			}
			node := v.Value().Syntax(cue.Final())
			b, err := format.Node(node)
			if err != nil {
				return templateContext, nil, errors.WithMessagef(err, "format status field %s", label)
			}
			status[label] = string(b)
		} else {
			status[label] = cue.BottomKind.String() // Use a default value for invalid fields
		}
	}

	if statusContext, ok := templateContext["status"].(map[string]interface{}); ok {
		statusContext["details"] = detailsMap
	} else {
		klog.Warningf("templateContext['status'] is not a map[string]interface{}, cannot store details")
	}

	return templateContext, status, nil
}

func formatRuntimeContext(templateContext map[string]interface{}, parameter interface{}) (string, error) {
	var paramBuff = "parameter: {}\n"

	bt, err := json.Marshal(templateContext)
	if err != nil {
		return "", errors.WithMessage(err, "json marshal template context")
	}
	ctxBuff := "context: " + string(bt) + "\n"

	bt, err = json.Marshal(parameter)
	if err != nil {
		return "", errors.WithMessage(err, "json marshal template parameters")
	}
	if string(bt) != "null" {
		paramBuff = "parameter: " + string(bt) + "\n"
	}
	return ctxBuff + paramBuff, nil
}
