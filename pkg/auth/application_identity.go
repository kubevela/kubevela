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

package auth

import (
	"context"

	"k8s.io/apiserver/pkg/authentication/user"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// ApplicationIdentity is the Application a render runs for and the user it acts as.
type ApplicationIdentity struct {
	Name      string
	Namespace string
	// User is GetUserInfoInAnnotation of the Application: the user its resources are
	// dispatched as. Its name is empty when the Application names no user and
	// AuthenticateApplication is off, which means the controller's own identity.
	User user.Info
}

type applicationIdentityKey struct{}

// WithApplicationIdentity records the Application a render runs for. Only trusted Go callers set
// it (the Application controller and webhook), never a definition: a provider that acts for an
// Application takes its name, namespace and user from here rather than from template parameters.
func WithApplicationIdentity(ctx context.Context, app *v1beta1.Application) context.Context {
	if app == nil {
		return ctx
	}
	return context.WithValue(ctx, applicationIdentityKey{}, ApplicationIdentity{
		Name:      app.Name,
		Namespace: app.Namespace,
		User:      GetUserInfoInAnnotation(&app.ObjectMeta),
	})
}

// ApplicationIdentityFrom returns the identity WithApplicationIdentity recorded, if any. With
// none recorded the caller is not the controller acting for an Application (a CLI, for one).
func ApplicationIdentityFrom(ctx context.Context) (ApplicationIdentity, bool) {
	id, ok := ctx.Value(applicationIdentityKey{}).(ApplicationIdentity)
	return id, ok
}
