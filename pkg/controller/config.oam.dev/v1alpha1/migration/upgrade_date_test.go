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

package migration

import (
	"context"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
)

// The suite's CRDs are installed before any legacy object it writes, which would date every one
// of them after the upgrade (legacyconfig.ConfigKindCreated). The suite dates the upgrade in the
// far future instead, so its legacy objects are pre-upgrade ones, and takes the upgrade record as it reads it.
func init() {
	upgrade := time.Now().AddDate(100, 0, 0)
	legacyconfig.ConfigKindCreated = func(context.Context, client.Reader) (time.Time, error) {
		return upgrade, nil
	}
	legacyconfig.LoadUpgradeRecord = func(ctx context.Context, r client.Reader) (map[string]string, error) {
		return legacyconfig.LegacyDigests(ctx, r, upgrade)
	}
}
