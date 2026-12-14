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
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/features"
)

// renderApp is the Application a render acts for.
type renderApp struct {
	name, namespace string
	// user is the user to act as, nil for the controller's own identity.
	user user.Info
}

// renderApplication returns the Application a render acts for. The controller and the webhook
// record it on the Go context (auth.WithApplicationIdentity, velaconfig.WithConsumerNamespace),
// and when they have, the template's context may only repeat it: a template naming another
// Application or namespace is refused, and the recorded values are written back into c so that
// the release's ownership labels carry them too.
//
// With nothing recorded the render is not the controller acting for an Application but a CLI
// acting as its caller (vela dry-run), and the template's context is taken as given, as the
// velaconfig reader does.
func renderApplication(ctx context.Context, c *ContextParams) (renderApp, error) {
	var named, namedNamespace string
	if c != nil {
		named, namedNamespace = c.AppName, c.AppNamespace
	}
	namespace, nsRecorded := velaconfig.ConsumerNamespaceFrom(ctx)
	id, idRecorded := auth.ApplicationIdentityFrom(ctx)
	if idRecorded {
		namespace, nsRecorded = id.Namespace, true
	}
	if !nsRecorded {
		return renderApp{name: named, namespace: namedNamespace}, nil
	}

	if namedNamespace != "" && namedNamespace != namespace {
		return renderApp{}, errors.Errorf("refusing helm render: the template's context names namespace %q but runs for an Application in %q", namedNamespace, namespace)
	}
	app := renderApp{name: named, namespace: namespace}
	if idRecorded {
		if named != "" && named != id.Name {
			return renderApp{}, errors.Errorf("refusing helm render: the template's context names Application %q but runs for %q", named, id.Name)
		}
		app.name = id.Name
		if id.User != nil && id.User.GetName() != "" {
			app.user = id.User
		}
	}
	if c != nil {
		c.AppName, c.AppNamespace = app.name, app.namespace
	}
	return app, nil
}

// actAsApplication returns the context a real install runs with: acting as the Application's
// user, as the controller dispatches its resources. Under AuthenticateApplication a render with
// no recorded Application installs nothing, since acting as the controller would undo the gate.
// A dry-run installs nothing and is returned as is.
func actAsApplication(ctx context.Context, app renderApp, chartSource string) (context.Context, error) {
	switch {
	case isDryRun(ctx):
		return ctx, nil
	case app.user != nil:
		return request.WithUser(ctx, app.user), nil
	case utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication):
		return nil, errors.Errorf("refusing to install chart %s: AuthenticateApplication is on but no Application identity was recorded for this render", chartSource)
	}
	return ctx, nil
}
