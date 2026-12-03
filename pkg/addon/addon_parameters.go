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
	"encoding/json"
	"fmt"
	"reflect"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/types"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
)

// AddonPreviousParameterDataKey is the key, in an addon's args Secret, of the
// parameters its most recent parameter change came from.
const AddonPreviousParameterDataKey = "addonPreviousParameterDataKey"

// ReadPreviousParameters sets pkg's PreviousParameters and PreviousScenarios,
// for a render with args, from the installed addon: the parameters and
// scenarios it was installed with when args differ from them, else the ones
// it recorded. They are recorded on pkg's plan too, so a later render with
// the same args carries them forward. Both stay nil on a fresh install.
func ReadPreviousParameters(ctx context.Context, cli client.Client, pkg *InstallPackage, args map[string]any) error {
	app, err := FetchAddonRelatedApp(ctx, cli, pkg.Name)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the installed addon %s: %w", pkg.Name, err)
	}
	installed, recorded, err := installedParameters(ctx, cli, pkg.Name)
	if err != nil {
		return err
	}
	plan, err := ReadPlan(app)
	if err != nil {
		return err
	}
	if !sameParameters(installed, args) {
		pkg.PreviousParameters = parameterValues(installed)
		if plan != nil {
			pkg.PreviousScenarios = plan.Scenarios
		}
	} else {
		pkg.PreviousParameters = recorded
		if plan != nil {
			pkg.PreviousScenarios = plan.PreviousScenarios
		}
	}
	if pkg.Plan != nil {
		pkg.Plan.PreviousScenarios = pkg.PreviousScenarios
	}
	return nil
}

// installedParameters are the parameters the addon name is installed with,
// empty when its args Secret is missing, and the previous parameters that
// Secret records, nil when it records none.
func installedParameters(ctx context.Context, cli client.Client, name string) (installed, recorded map[string]any, err error) {
	sec := &corev1.Secret{}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: addonutil.Addon2SecName(name)}, sec); err != nil {
		if apierrors.IsNotFound(err) {
			return map[string]any{}, nil, nil
		}
		return nil, nil, fmt.Errorf("read the parameters of the installed addon %s: %w", name, err)
	}
	installed = map[string]any{}
	if raw, ok := sec.Data[AddonParameterDataKey]; ok {
		if err := json.Unmarshal(raw, &installed); err != nil {
			return nil, nil, fmt.Errorf("read the parameters of the installed addon %s: %w", name, err)
		}
	}
	if raw, ok := sec.Data[AddonPreviousParameterDataKey]; ok {
		if err := json.Unmarshal(raw, &recorded); err != nil {
			return nil, nil, fmt.Errorf("read the previous parameters of the installed addon %s: %w", name, err)
		}
	}
	return installed, recorded, nil
}

// sameParameters reports whether a and b set the same parameters, leaving
// out the scheduling the CLI records beside them.
func sameParameters(a, b map[string]any) bool {
	return reflect.DeepEqual(parameterValues(a), parameterValues(b))
}

func parameterValues(args map[string]any) map[string]any {
	out := map[string]any{}
	b, err := json.Marshal(args)
	if err != nil {
		return args
	}
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		out = map[string]any{}
	}
	delete(out, SchedulingArg)
	return out
}
