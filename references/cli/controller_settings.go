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

	"github.com/spf13/pflag"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// controllerSettingDefault ends the help of a flag that defaults to vela-core's setting.
const controllerSettingDefault = "Defaults to vela-core's setting, which it publishes from 1.12"

// useControllerSettings resolves types with the settings vela-core publishes in its system
// namespace, vela-system when namespace is empty, except any that a flag in fs sets. fs may be nil.
func useControllerSettings(ctx context.Context, cli client.Reader, namespace string, fs *pflag.FlagSet) error {
	if namespace == "" {
		namespace = oam.SystemDefinitionNamespace
	}
	published, err := features.ReadSettings(ctx, cli, namespace)
	if err != nil {
		return err
	}
	oam.UseSettings(published, func(name string) bool {
		if fs == nil {
			return false
		}
		f := fs.Lookup(name)
		return f != nil && f.Changed
	})
	return nil
}

// syncControllerSettings is useControllerSettings with the client of c.
func syncControllerSettings(ctx context.Context, c common.Args, namespace string, fs *pflag.FlagSet) error {
	cli, err := c.GetClient()
	if err != nil {
		return err
	}
	return useControllerSettings(ctx, cli, namespace, fs)
}
