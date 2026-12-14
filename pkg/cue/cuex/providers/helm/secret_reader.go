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

	"github.com/kubevela/pkg/util/singleton"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/auth"
)

// applicationReader returns the reader for a Secret or ConfigMap a render reads on its
// Application's behalf (valuesFrom, chart.auth.secretRef). Under AuthenticateApplication each
// read is first reviewed for the Application's user, so the controller's cluster-wide rights do
// not stand in for theirs; with the gate off it is the controller's own client, as before.
//
// Under the gate a render with no recorded Application has no user to review for, and every
// read made through this reader is refused (fail closed): the controller and the webhook record
// the Application, and the vela CLI, which records none, runs with the gate off. A Helm
// registry's Secret is not read through it (see authSecretReader).
func applicationReader(ctx context.Context) client.Reader {
	cli := singleton.KubeClient.Get()
	var u user.Info
	if id, ok := auth.ApplicationIdentityFrom(ctx); ok {
		u = id.User
	}
	return auth.ReaderForApplicationUser(cli, cli, u)
}

// authSecretReader returns the reader for a chart credentials Secret. A Helm registry's Secret is
// the operator's grant to the namespaces the registry allows, so it is read as the controller;
// a Secret the chart names itself is read as the Application's user may.
func authSecretReader(ctx context.Context, ref secretRef) client.Reader {
	if ref.Registry != "" {
		return singleton.KubeClient.Get()
	}
	return applicationReader(ctx)
}
