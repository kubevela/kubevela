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

package utils

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	"github.com/oam-dev/kubevela/pkg/webhook/utils/guardtest"
)

// kstatusPolicy is a health policy whose literal kstatus block carries fields,
// which ValidateKStatusPolicy evaluates to check the block.
func kstatusPolicy(fields string) string {
	return "isHealth: true\nkstatus: {\nenabled: true\n" + fields + "}\n"
}

const kstatusTypo = "kstatus: {enabled: true, strcit: true}"

func TestValidateKStatusEvaluatesInTheChild(t *testing.T) {
	guardtest.Run(t, func(t *testing.T, template string) {
		before := subproc.Spawns()
		err := ValidateKStatus(context.Background(), &common.Status{HealthPolicy: kstatusPolicy(template)})
		var budget *subproc.ErrBudgetExceeded
		require.ErrorAs(t, err, &budget)
		require.Contains(t, err.Error(), "healthPolicy: ")
		require.Contains(t, err.Error(), guardtest.Denial)
		require.Greater(t, subproc.Spawns(), before)
	})

	inProcess := func(policy string) error {
		prev := subproc.SetEnabled(false)
		defer subproc.SetEnabled(prev)
		return ValidateKStatus(context.Background(), &common.Status{HealthPolicy: policy})
	}
	deep := "kstatus: {enabled: true}\nx: " + strings.Repeat("[", nesting.MaxDepth+1) + strings.Repeat("]", nesting.MaxDepth+1)
	for name, policy := range map[string]string{"a typo": kstatusTypo, "a policy nested too deeply": deep} {
		t.Run(name+" is refused as it is in-process", func(t *testing.T) {
			want := inProcess(policy)
			require.Error(t, want)
			guardtest.Enable(t)
			before := subproc.Spawns()
			err := ValidateKStatus(context.Background(), &common.Status{HealthPolicy: policy})
			require.EqualError(t, err, want.Error())
			require.Equal(t, before+1, subproc.Spawns(), "judged in the child")
		})
	}

	t.Run("a valid block is admitted, and remembered", func(t *testing.T) {
		guardtest.Enable(t)
		subproc.ForgetResultsForTest()
		status := &common.Status{HealthPolicy: kstatusPolicy(`exclude: [{output: "cfg"}]`)}
		before := subproc.Spawns()
		require.NoError(t, ValidateKStatus(context.Background(), status))
		require.NoError(t, ValidateKStatus(context.Background(), status))
		require.Equal(t, before+1, subproc.Spawns())
	})

	t.Run("a policy without a kstatus block spawns nothing", func(t *testing.T) {
		guardtest.Enable(t)
		before := subproc.Spawns()
		require.NoError(t, ValidateKStatus(context.Background(), &common.Status{HealthPolicy: "isHealth: true"}))
		require.NoError(t, ValidateKStatus(context.Background(), nil))
		require.Equal(t, before, subproc.Spawns())
	})
}

func TestValidateKStatusInProcessWhenIsolationIsOff(t *testing.T) {
	prev := subproc.SetEnabled(false)
	defer subproc.SetEnabled(prev)
	before := subproc.Spawns()
	err := ValidateKStatus(context.Background(), &common.Status{HealthPolicy: kstatusTypo})
	require.ErrorContains(t, err, `healthPolicy: kstatus: unknown field "strcit"`)
	require.Equal(t, before, subproc.Spawns())
}
