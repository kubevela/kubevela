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

package application

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/accessrules"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/scopeconfine"
)

// Every check reads the one Store the controller installs.
func TestInstallAccessRules(t *testing.T) {
	prevRules, prevChecker, prevGrantRules := accessrules.Default, scopeconfine.Default, renderscope.DefaultGrants.Rules
	t.Cleanup(func() {
		accessrules.Default, scopeconfine.Default, renderscope.DefaultGrants.Rules = prevRules, prevChecker, prevGrantRules
	})
	scopeconfine.Default = scopeconfine.NewChecker(nil, func() client.Reader { return nil }, time.Second)
	store := accessrules.NewStore(func() client.Reader { return nil }, time.Second, nil)

	installAccessRules(store)
	require.Same(t, store, accessrules.Default)
	require.Same(t, store, scopeconfine.Default.Rules)
	require.Same(t, store, renderscope.DefaultGrants.Rules.(*accessrules.Store))
}
