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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// addonAppWithPlan is addon name's Application, recording plan when it has one.
func addonAppWithPlan(t *testing.T, name string, plan *Plan) *v1beta1.Application {
	t.Helper()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "addon-" + name, Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{oam.LabelAddonName: name},
	}}
	if plan != nil {
		require.NoError(t, RecordPlan(app, plan))
	}
	return app
}

// kservePlan is kserve's plan with the flux scenario as given, which is what
// its fluxcd dependency applies under.
func kservePlan(flux bool) *Plan {
	p := &Plan{Addon: "kserve", Version: "1.0.0", Scenarios: map[string]bool{"flux": flux, "argo": !flux}}
	if flux {
		p.Dependencies = append(p.Dependencies, PlannedDependency{Name: "fluxcd", Version: ">=4.0.0", From: MetadataCUEFileName, Scenarios: []string{"flux"}})
	}
	return p
}

func TestDisableRefusesWhileAnotherAddonDependsOnIt(t *testing.T) {
	ctx := context.Background()
	deleting := addonAppWithPlan(t, "kserve", kservePlan(true))
	deleting.Finalizers = []string{"app.oam.dev/resource-tracker-finalizer"}
	unscoped := addonAppWithPlan(t, "kit", &Plan{Addon: "kit", Dependencies: []PlannedDependency{{Name: "fluxcd", From: MetadataFileName}}})
	stale := kservePlan(false)
	stale.Dependencies = []PlannedDependency{{Name: "fluxcd", From: MetadataCUEFileName, Scenarios: []string{"flux"}}}

	cases := map[string]struct {
		others  []client.Object
		deleted []string
		force   bool
		wantErr string
	}{
		"a dependent installed": {
			others:  []client.Object{addonAppWithPlan(t, "kserve", kservePlan(true))},
			wantErr: "addon kserve depends on fluxcd (scenario flux); disable kserve first, or use --force",
		},
		"a dependent being deleted": {
			others:  []client.Object{deleting},
			deleted: []string{"addon-kserve"},
			wantErr: "addon kserve depends on fluxcd (scenario flux) and is still being deleted; wait for it to go, or use --force",
		},
		"a dependency without a scenario": {
			others:  []client.Object{unscoped},
			wantErr: "addon kit depends on fluxcd; disable kit first, or use --force",
		},
		"a dependency whose scenario does not hold": {
			others: []client.Object{addonAppWithPlan(t, "kserve", stale)},
		},
		"a dependent's plan without the dependency": {
			others: []client.Object{addonAppWithPlan(t, "kserve", kservePlan(false))},
		},
		"a dependent, forced": {
			others: []client.Object{addonAppWithPlan(t, "kserve", kservePlan(true))},
			force:  true,
		},
		"no dependents": {
			others: []client.Object{addonAppWithPlan(t, "legacy", nil)},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			objs := append([]client.Object{addonAppWithPlan(t, "fluxcd", nil)}, tc.others...)
			cli := icClient(interceptor.Funcs{}, objs...)
			for _, d := range tc.deleted {
				app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: d, Namespace: velatypes.DefaultKubeVelaNS}}
				require.NoError(t, cli.Delete(ctx, app))
			}

			err := DisableAddon(ctx, cli, "fluxcd", nil, tc.force)
			flux := &v1beta1.Application{}
			getErr := cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-fluxcd"}, flux)
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				assert.NoError(t, getErr, "a refused disable leaves the addon in place")
				return
			}
			require.NoError(t, err)
			assert.True(t, apierrors.IsNotFound(getErr), "the addon is disabled")
		})
	}
}

func TestDisableNamesEveryDependent(t *testing.T) {
	ctx := context.Background()
	argo := &Plan{Addon: "rollouts", Scenarios: map[string]bool{"flux": true, "argo": true},
		Dependencies: []PlannedDependency{{Name: "fluxcd", From: MetadataCUEFileName, Scenarios: []string{"argo", "flux"}}}}
	cli := icClient(interceptor.Funcs{},
		addonAppWithPlan(t, "fluxcd", nil),
		addonAppWithPlan(t, "kserve", kservePlan(true)),
		addonAppWithPlan(t, "rollouts", argo),
	)
	err := DisableAddon(ctx, cli, "fluxcd", nil, false)
	require.EqualError(t, err, "addon kserve depends on fluxcd (scenario flux); disable kserve first, or use --force\n"+
		"addon rollouts depends on fluxcd (scenarios argo, flux); disable rollouts first, or use --force")
}
