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

package appfile

import (
	"context"
	"fmt"
	"strings"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	velacache "github.com/oam-dev/kubevela/pkg/cache"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// UserCanGetDefinition reports whether user may get the definition of resource
// (componentdefinitions, traitdefinitions, ...) installed as name, where it is
// installed: in vela-system, else in appNamespace. A grant in a namespace the
// definition is not installed in does not count, so a wildcard grant on the
// app namespace never reaches a definition that exists only in vela-system. A
// revision pinned on name (webservice@v1) is dropped: RBAC is written against
// the definition, not its DefinitionRevision. The error means the check could
// not be made, not that it was denied.
func UserCanGetDefinition(ctx context.Context, cli client.Client, user authenticationv1.UserInfo, resource, name, appNamespace string) (bool, error) {
	name = velacache.BaseTypeName(name)
	canGetIn := func(namespace string) (bool, error) {
		return auth.UserCan(ctx, cli, user, authorizationv1.ResourceAttributes{
			Verb: "get", Group: v1beta1.Group, Version: v1beta1.Version, Resource: resource, Namespace: namespace, Name: name,
		})
	}
	// vela-system first, where most definitions are.
	allowed, err := canGetIn(oam.SystemDefinitionNamespace)
	if err != nil {
		return false, fmt.Errorf("failed to check %s permission in system namespace: %w", resource, err)
	}
	if allowed {
		exists, err := definitionExistsIn(ctx, cli, resource, name, oam.SystemDefinitionNamespace)
		if err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
		klog.V(4).Infof("%s %q does not exist in vela-system, checking app namespace", resource, name)
	}
	if appNamespace == oam.SystemDefinitionNamespace {
		return false, nil
	}
	allowed, err = canGetIn(appNamespace)
	if err != nil {
		return false, fmt.Errorf("failed to check %s permission in namespace %s: %w", resource, appNamespace, err)
	}
	if !allowed {
		return false, nil
	}
	return definitionExistsIn(ctx, cli, resource, name, appNamespace)
}

// definitionExistsIn reports whether a definition of resource named name is in namespace.
func definitionExistsIn(ctx context.Context, cli client.Reader, resource, name, namespace string) (bool, error) {
	var obj client.Object
	switch resource {
	case "componentdefinitions":
		obj = &v1beta1.ComponentDefinition{}
	case "traitdefinitions":
		obj = &v1beta1.TraitDefinition{}
	case "policydefinitions":
		obj = &v1beta1.PolicyDefinition{}
	case "workflowstepdefinitions":
		obj = &v1beta1.WorkflowStepDefinition{}
	case "sourcedefinitions":
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(v1beta1.SchemeGroupVersion.WithKind(v1beta1.SourceDefinitionKind))
		obj = u
	default:
		return false, fmt.Errorf("unknown resource type: %s", resource)
	}
	if err := cli.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Refusal is the refusal of the redirect for username, who may not get the
// definition it is redirected to.
func (r TypeReplacement) Refusal(username string) string {
	return fmt.Sprintf("type %q is redirected to %q, which user %q cannot get", r.Type, r.ReplacedBy, username)
}

// RedirectCheckError is a redirect check that could not be made, as opposed
// to one that refused the redirect.
type RedirectCheckError struct{ err error }

func (e *RedirectCheckError) Error() string { return e.err.Error() }

func (e *RedirectCheckError) Unwrap() error { return e.err }

// PermitRedirects checks that user may get the definition each redirect in rs
// is redirected to, as admission checks a type an Application names, with the
// Application in appNamespace. It returns rs with each refused redirect marked
// Denied, and an error joining their refusals, or a *RedirectCheckError for
// the first check that could not be made.
func PermitRedirects(ctx context.Context, cli client.Client, user authenticationv1.UserInfo, appNamespace string, rs []TypeReplacement) ([]TypeReplacement, error) {
	out := make([]TypeReplacement, len(rs))
	var refusals []string
	for i, r := range rs {
		out[i] = r
		allowed, err := UserCanGetDefinition(ctx, cli, user, strings.ToLower(r.Kind)+"s", naming.DefinitionNameOf(r.ReplacedBy), appNamespace)
		if err != nil {
			return rs, &RedirectCheckError{err: fmt.Errorf("cannot check whether user %q may get %s %q: %w", user.Username, r.Kind, r.ReplacedBy, err)}
		}
		if !allowed {
			out[i].Denied = true
			refusals = append(refusals, r.Refusal(user.Username))
		}
	}
	if len(refusals) > 0 {
		return out, fmt.Errorf("%s", strings.Join(refusals, "; "))
	}
	return out, nil
}
