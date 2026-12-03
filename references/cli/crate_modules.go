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

package cli

import (
	"context"
	"errors"

	"sigs.k8s.io/controller-runtime/pkg/client"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
)

// offlineFlag is the flag that stops a command fetching the definition
// modules crate lines name.
const offlineFlag = "offline"

// errOffline is what fetching a module reports under --offline.
var errOffline = errors.New("--" + offlineFlag + " fetches no modules; run without it to read the module from the crate registries")

// moduleFetcher fetches the module a crate line names through the crate
// registries of the cluster getClient reaches, from the default registry when
// the source names none. The cluster is reached only when a line names a
// module. Offline, every fetch fails with errOffline.
func moduleFetcher(offline bool, getClient func() (client.Client, error)) pkgcrate.ModuleFetcher {
	if offline {
		return func(context.Context, pkgcrate.Source) (*pkgcrate.Module, error) { return nil, errOffline }
	}
	return func(ctx context.Context, src pkgcrate.Source) (*pkgcrate.Module, error) {
		cli, err := getClient()
		if err != nil {
			return nil, err
		}
		return crateservice.ModuleFetcher(pkgcrate.NewStore(cli), "")(ctx, src)
	}
}

// crateFetcher fetches a crate an addon imports through the crate registries
// of the cluster getClient reaches. Offline it is nil, so nothing is fetched.
func crateFetcher(offline bool, getClient func() (client.Client, error)) pkgaddon.CrateFetcher {
	if offline {
		return nil
	}
	return func(ctx context.Context, registry, name, version string) (*pkgcrate.Crate, error) {
		cli, err := getClient()
		if err != nil {
			return nil, err
		}
		return pkgaddon.RegistryCrateFetcher(cli)(ctx, registry, name, version)
	}
}
