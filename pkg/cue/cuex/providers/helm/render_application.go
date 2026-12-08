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

package helm

import (
	"context"

	"github.com/pkg/errors"

	"github.com/oam-dev/kubevela/pkg/auth"
)

// renderApp is the Application a render acts for.
type renderApp struct {
	name, namespace string
}

// renderApplication returns the Application a render acts for. The controller and the webhook
// record it on the Go context (auth.WithApplicationIdentity), and when they have, the template's
// context may only repeat it: a template naming another Application or namespace is refused,
// and the recorded values are written back into c so that the release's ownership labels carry
// them too.
//
// With nothing recorded the render is not the controller acting for an Application but a CLI
// acting as its caller (vela dry-run), and the template's context is taken as given.
func renderApplication(ctx context.Context, c *ContextParams) (renderApp, error) {
	var named, namedNamespace string
	if c != nil {
		named, namedNamespace = c.AppName, c.AppNamespace
	}
	id, recorded := auth.ApplicationIdentityFrom(ctx)
	if !recorded {
		return renderApp{name: named, namespace: namedNamespace}, nil
	}
	if namedNamespace != "" && namedNamespace != id.Namespace {
		return renderApp{}, errors.Errorf("refusing helm render: the template's context names namespace %q but runs for an Application in %q", namedNamespace, id.Namespace)
	}
	if named != "" && named != id.Name {
		return renderApp{}, errors.Errorf("refusing helm render: the template's context names Application %q but runs for %q", named, id.Name)
	}
	if c != nil {
		c.AppName, c.AppNamespace = id.Name, id.Namespace
	}
	return renderApp{name: id.Name, namespace: id.Namespace}, nil
}
