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

package config

import (
	"context"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The suite's CRDs are installed before any legacy object it writes, which would date every one
// of them after the upgrade. The suites date the upgrade in the far future instead, so their
// legacy objects are pre-upgrade ones, and take the upgrade record as they read it; the specs
// for the evidence rules set their own date and take a real record (upgradeNow).
func init() {
	ConfigKindCreated = func(context.Context, client.Reader) (time.Time, error) {
		return farFutureUpgrade, nil
	}
	// read through the suite's own client: a spec's client may count or refuse lists
	LoadUpgradeRecord = func(ctx context.Context, _ client.Reader) (map[string]string, error) {
		return LegacyDigests(ctx, k8sClient, farFutureUpgrade)
	}
}

// realLoadUpgradeRecord is the record's reader before init replaced it.
var realLoadUpgradeRecord = LoadUpgradeRecord

var farFutureUpgrade = time.Now().AddDate(100, 0, 0)
