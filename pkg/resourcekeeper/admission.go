/*
Copyright 2021 The KubeVela Authors.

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

package resourcekeeper

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

var (
	// AllowCrossNamespaceResource indicates whether application can apply resources into other namespaces
	AllowCrossNamespaceResource = true
	// AllowResourceTypes if not empty, application can only apply resources with specified types
	AllowResourceTypes = ""
)

// AdmissionCheck check whether resources dispatch/deletion is admitted
func (h *resourceKeeper) AdmissionCheck(ctx context.Context, manifests []*unstructured.Unstructured) error {
	return CheckAdmission(ctx, h.app.GetNamespace(), manifests)
}

// AdmissionRestricted reports whether anything confines what an Application may own: either
// admission flag, or a check set with SetAdmissionCheck.
func AdmissionRestricted() bool {
	admissionCheckMu.RLock()
	installed := admissionCheck != nil
	admissionCheckMu.RUnlock()
	return installed || !AllowCrossNamespaceResource || AllowResourceTypes != ""
}

// CheckAdmission applies the admission flags, then the check installed with
// SetAdmissionCheck, to manifests owned by an Application in ownerNamespace: what
// AdmissionCheck applies at dispatch, for callers that create objects by other means (the
// Helm provider). A cluster-scoped manifest has an empty namespace.
func CheckAdmission(ctx context.Context, ownerNamespace string, manifests []*unstructured.Unstructured) error {
	owner := &v1beta1.Application{}
	owner.SetNamespace(ownerNamespace)
	for _, handler := range []ResourceAdmissionHandler{
		&NamespaceAdmissionHandler{app: owner},
		&ResourceTypeAdmissionHandler{},
	} {
		if err := handler.Validate(ctx, manifests); err != nil {
			return err
		}
	}
	admissionCheckMu.RLock()
	check := admissionCheck
	admissionCheckMu.RUnlock()
	if check != nil {
		return check(ctx, ownerNamespace, manifests)
	}
	return nil
}

// RunAdmissionCheck runs only the check set with SetAdmissionCheck, if any, without the flags'
// handlers: for an object a caller must check that the owner does not dispatch itself, such as
// the record Helm stores a release in.
func RunAdmissionCheck(ctx context.Context, ownerNamespace string, manifests []*unstructured.Unstructured) error {
	admissionCheckMu.RLock()
	check := admissionCheck
	admissionCheckMu.RUnlock()
	if check == nil {
		return nil
	}
	return check(ctx, ownerNamespace, manifests)
}

// AdmissionCheckFunc decides whether an owner in ownerNamespace may dispatch or delete
// manifests. It may change the manifests, to remove what must not reach the cluster.
type AdmissionCheckFunc func(ctx context.Context, ownerNamespace string, manifests []*unstructured.Unstructured) error

var (
	admissionCheckMu sync.RWMutex
	admissionCheck   AdmissionCheckFunc
)

// SetAdmissionCheck adds check to the end of the admission chain, replacing any set before,
// and returns a function that restores the previous one. The controller sets the checks that
// need more than this package may import.
func SetAdmissionCheck(check AdmissionCheckFunc) (restore func()) {
	admissionCheckMu.Lock()
	prev := admissionCheck
	admissionCheck = check
	admissionCheckMu.Unlock()
	return func() {
		admissionCheckMu.Lock()
		admissionCheck = prev
		admissionCheckMu.Unlock()
	}
}

// ResourceAdmissionHandler defines the handler to validate the admission of resource operation
type ResourceAdmissionHandler interface {
	Validate(ctx context.Context, manifests []*unstructured.Unstructured) error
}

// NamespaceAdmissionHandler defines the handler to validate if the resource namespace is valid to be dispatch/delete
type NamespaceAdmissionHandler struct {
	app *v1beta1.Application
}

// Validate check if cross namespace is available
func (h *NamespaceAdmissionHandler) Validate(_ context.Context, manifests []*unstructured.Unstructured) error {
	if !AllowCrossNamespaceResource {
		for _, manifest := range manifests {
			if manifest.GetNamespace() != h.app.GetNamespace() {
				return errors.Errorf("forbidden resource: %s %s/%s is outside the namespace of application", manifest.GetKind(), manifest.GetNamespace(), manifest.GetName())
			}
		}
	}
	return nil
}

// ResourceTypeAdmissionHandler defines the handler to validate if the resource type is valid to be dispatch/delete
type ResourceTypeAdmissionHandler struct{}

// resourceTypeRules is the parsed form of AllowResourceTypes.
type resourceTypeRules struct {
	isWhiteList bool
	// whitelist entries, matched on the exact Kind.version[.group]
	resourceTypes map[string]struct{}
	// blacklist entries, matched on group and kind in any version
	groupKinds map[schema.GroupKind]struct{}
}

var (
	resourceTypeRulesMu sync.Mutex
	// the zero value matches the parsed empty value
	resourceTypeRulesValue string
	resourceTypeRulesCache *resourceTypeRules
	resourceTypeRulesErr   error
)

// ValidateAllowResourceTypes checks that AllowResourceTypes can be parsed
func ValidateAllowResourceTypes() error {
	_, err := getResourceTypeRules()
	return err
}

// getResourceTypeRules returns the parsed AllowResourceTypes, parsing it again only when the value changes
func getResourceTypeRules() (*resourceTypeRules, error) {
	value := AllowResourceTypes
	resourceTypeRulesMu.Lock()
	defer resourceTypeRulesMu.Unlock()
	if resourceTypeRulesValue != value {
		resourceTypeRulesCache, resourceTypeRulesErr = parseAllowResourceTypes(value)
		resourceTypeRulesValue = value
	}
	return resourceTypeRulesCache, resourceTypeRulesErr
}

// parseAllowResourceTypes parses "whitelist:<types>" or "blacklist:<types>", where types is a comma separated
// list of Kind.version[.group]. An empty value returns nil rules, which allow every type.
func parseAllowResourceTypes(value string) (*resourceTypeRules, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	rules := &resourceTypeRules{}
	var list string
	switch {
	case strings.HasPrefix(value, "whitelist:"):
		rules.isWhiteList = true
		rules.resourceTypes = make(map[string]struct{})
		list = strings.TrimPrefix(value, "whitelist:")
	case strings.HasPrefix(value, "blacklist:"):
		rules.groupKinds = make(map[schema.GroupKind]struct{})
		list = strings.TrimPrefix(value, "blacklist:")
	default:
		return nil, errors.Errorf("invalid allow resource types %q: must start with whitelist: or blacklist:", value)
	}
	for _, t := range strings.Split(list, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if rules.isWhiteList {
			rules.resourceTypes[t] = struct{}{}
			continue
		}
		// a blacklist entry that matches nothing would leave its type allowed
		parts := strings.SplitN(t, ".", 3)
		invalid := errors.Errorf("invalid allow resource types %q: entry %q must be Kind.version[.group]", value, t)
		// kind and group are checked as the API server checks a CRD's kind and group
		if len(parts) < 2 || len(validation.IsDNS1035Label(strings.ToLower(parts[0]))) > 0 || !isVersion(parts[1]) {
			return nil, invalid
		}
		var group string
		if len(parts) == 3 && !strings.EqualFold(parts[2], "core") {
			group = parts[2]
			if len(validation.IsDNS1123Subdomain(strings.ToLower(group))) > 0 {
				return nil, invalid
			}
		}
		rules.groupKinds[blacklistKey(group, parts[0])] = struct{}{}
	}
	return rules, nil
}

// isVersion reports whether v looks like an API version, such as v1 or v2beta1.
func isVersion(v string) bool {
	if len(v) < 2 || v[0] != 'v' || v[1] < '0' || v[1] > '9' {
		return false
	}
	for _, c := range v {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// blacklistKey is the key a blacklist matches on: group and kind, whatever the version or the kind's case.
func blacklistKey(group, kind string) schema.GroupKind {
	return schema.GroupKind{Group: strings.ToLower(group), Kind: strings.ToLower(kind)}
}

// Validate check if resource type is valid
func (h *ResourceTypeAdmissionHandler) Validate(_ context.Context, manifests []*unstructured.Unstructured) error {
	rules, err := getResourceTypeRules()
	if err != nil {
		return errors.Wrap(err, "forbidden resource: cannot check resource types")
	}
	if rules == nil {
		return nil
	}
	for _, manifest := range manifests {
		gvk := manifest.GetObjectKind().GroupVersionKind()
		var found bool
		if rules.isWhiteList {
			resourceType := fmt.Sprintf("%s.%s", manifest.GetKind(), gvk.Version)
			if gvk.Group != "" {
				resourceType += "." + gvk.Group
			}
			_, found = rules.resourceTypes[resourceType]
		} else {
			_, found = rules.groupKinds[blacklistKey(gvk.Group, manifest.GetKind())]
		}
		if rules.isWhiteList != found {
			return errors.Errorf("forbidden resource: type (%s) of resource %s/%s is not allowed", manifest.GetKind(), manifest.GetNamespace(), manifest.GetName())
		}
	}
	return nil
}
