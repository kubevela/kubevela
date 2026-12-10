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
	"encoding/json"
	"errors"
	"math"
	"strings"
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

// JSONSize is exactly the encoded size for the values providers read, without encoding them,
// escapes and number formats included: a value that undercounts would let escaped data past a
// byte bound it exceeds as JSON.
func TestJSONSize(t *testing.T) {
	escapes := "q\"b\\n\nr\rt\tc\b\f\x01\x1f\x7f<a>&b\u2028\u2029 \u00e9\u4e16\U0001F600"
	values := []interface{}{
		nil, "a", "", escapes, strings.Repeat("<", 1024), true, false, int64(-1234), 3, int32(-7),
		1.5, 0.0, math.Copysign(0, -1), 1e-6, 1e-7, 1.5e-300, 1e20, 1e21, 123456789e15, -2.5e-8, 1e100,
		float32(1e-7), float32(3.25), float32(1e21), float32(16777216.5),
		json.Number("12"), json.Number(""),
		map[string]interface{}{},
		map[string]interface{}(nil),
		[]interface{}{},
		[]interface{}(nil),
		map[string]interface{}{
			"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]interface{}{"name": "x", "labels": map[string]interface{}{"a": "b"}, "generation": int64(3)},
			"data":     map[string]interface{}{"big": strings.Repeat("v", 4096), escapes: escapes},
			"items":    []interface{}{1.25, "s", nil, map[string]interface{}{"k": false}, 1e-9},
		},
		map[string]string{"a": "b", "cc": "dd", escapes: escapes},
		map[string]string{},
		map[string]string(nil),
		[]string{"x", "yy", escapes},
		[]string{},
		[]string(nil),
		struct {
			A string `json:"a"`
		}{A: "z"},
	}
	for _, v := range values {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := JSONSize(v), int64(len(b)); got != want {
			t.Errorf("JSONSize(%s) = %d, encoded %d", b, got, want)
		}
	}
	// invalid UTF-8 is counted as the \ufffd escape, which is never less than what is written
	for _, v := range []interface{}{"\xff\xfe\xe2\x82 x", map[string]string{"\xff": "\xc3"}} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := JSONSize(v), int64(len(b)); got < want {
			t.Errorf("JSONSize(%q) = %d, encoded %d", b, got, want)
		}
	}
	// json.Marshal refuses these; they count as null rather than as nothing
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got := JSONSize(f); got != 4 {
			t.Errorf("JSONSize(%v) = %d, want 4", f, got)
		}
	}
}
