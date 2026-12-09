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

package readbudget

import (
	"context"
	"errors"
	"testing"
)

func TestReserve(t *testing.T) {
	if err := Reserve(context.Background(), 1<<30); err != nil {
		t.Fatalf("without a Reserver nothing is refused: %v", err)
	}
	var got int64
	refused := errors.New("no room")
	ctx := WithReserver(context.Background(), func(_ context.Context, n int64) error {
		got += n
		if got > 10 {
			return refused
		}
		return nil
	})
	if err := Reserve(ctx, 10); err != nil {
		t.Fatalf("within the reserver's room: %v", err)
	}
	if err := Reserve(ctx, 1); !errors.Is(err, refused) {
		t.Fatalf("the reserver's refusal is returned, got %v", err)
	}
	if got != 11 {
		t.Fatalf("the reserver saw %d bytes, want 11", got)
	}
}
