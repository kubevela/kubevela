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

package schema

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"github.com/stretchr/testify/require"
)

// conjunctionOf is a parameter of n bools that one `if` ANDs together.
func conjunctionOf(n int) string {
	var b strings.Builder
	b.WriteString("parameter: {\n")
	terms := make([]string, n)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "\tb%d: bool\n", i)
		terms[i] = fmt.Sprintf("b%d", i)
	}
	fmt.Fprintf(&b, "\tif %s {x: string}\n}\n", strings.Join(terms, " && "))
	return b.String()
}

// The discriminators one `if` reads together were evaluated in
// every combination, 2^k of them for k bools, with nothing to stop the walk.
func TestGenerateBoundsDiscriminatorCombinations(t *testing.T) {
	t.Run("one if over 32 bools stops the walk fast", func(t *testing.T) {
		err := runWithin(t, func(ctx context.Context) error {
			val, src, err := compilePruned(ctx, conjunctionOf(32), "parameter")
			if err == nil {
				_, err = BuildFieldContext(ctx, val.LookupPath(cue.ParsePath("parameter")), src)
			}
			return err
		})
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrSchemaBudget), "%v", err)
		require.Contains(t, err.Error(), fmt.Sprint(maxDiscriminatorCombinations))
	})

	t.Run("a few discriminators read together are still joined", func(t *testing.T) {
		ps, err := GenerateParameterSchemas(context.Background(), conjunctionOf(4))
		require.NoError(t, err)
		require.Len(t, conditionsOf(t, ps.UI, "x"), 4)
	})

	t.Run("a cancelled context stops a walk without conditions", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		src := "parameter: {a: string, b: {c: int}}"
		val, _, err := compilePruned(context.Background(), src, "parameter")
		require.NoError(t, err)
		_, err = BuildFieldContext(ctx, val.LookupPath(cue.ParsePath("parameter")), src)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("a cancelled context stops the walk", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := GenerateParameterSchemas(ctx, conjunctionOf(4))
		require.ErrorIs(t, err, context.Canceled)
	})
}

// Charging a walk's budget counts each discriminator's outcomes without building them.
func TestTheBudgetCountsOutcomesWithoutBuildingThem(t *testing.T) {
	values := make([]any, 100)
	for i := range values {
		values[i] = fmt.Sprint(i)
	}
	ds := []*discriminator{{values: values}, {}} // 200 combinations, within the budget
	w := &walker{ctx: context.Background(), fillCost: 1}
	ok := true
	allocs := testing.AllocsPerRun(10, func() {
		w.fills = 0
		ok = ok && w.budget(ds)
	})
	require.True(t, ok)
	require.Zero(t, allocs)
}
