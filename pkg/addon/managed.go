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

package addon

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// ManagedByApplicationError refuses a change to an addon that an Application
// installs: the Application would put its own version back, or be left with a
// component whose addon is gone.
type ManagedByApplicationError struct {
	Addon       string
	Application ApplicationRef
}

func (e *ManagedByApplicationError) Error() string {
	return fmt.Sprintf("addon %s is managed by Application %s/%s; change it there", e.Addon, e.Application.Namespace, e.Application.Name)
}

// managingApplication is the Application that applied app, an addon's
// Application, or nil when app was enabled on its own.
func managingApplication(app *v1beta1.Application) *ApplicationRef {
	name, namespace := app.GetLabels()[oam.LabelAppName], app.GetLabels()[oam.LabelAppNamespace]
	if name == "" || (name == app.Name && namespace == app.Namespace) {
		return nil
	}
	return &ApplicationRef{Namespace: namespace, Name: name}
}

// checkUnmanaged refuses when app, addon name's Application, is managed by an
// Application that still exists. One that cannot be read is taken to exist.
func checkUnmanaged(ctx context.Context, cli client.Client, name string, app *v1beta1.Application) error {
	manager := managingApplication(app)
	if manager == nil {
		return nil
	}
	err := cli.Get(ctx, client.ObjectKey{Namespace: manager.Namespace, Name: manager.Name}, &v1beta1.Application{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return &ManagedByApplicationError{Addon: name, Application: *manager}
}
