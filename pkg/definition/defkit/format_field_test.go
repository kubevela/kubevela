/*
Copyright 2025 The KubeVela Authors.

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

package defkit

import "testing"

func TestFormatFieldToCUEGeneralTemplate(t *testing.T) {
	g := &CUEGenerator{}
	// Any template with one %v per argument renders as concatenation, not as a quoted
	// template with the %v left in it.
	got := g.formatFieldToCUE(&FormatField{format: "svc-%v", args: []FieldValue{FieldRef("port")}})
	if want := `"svc-" + strconv.FormatInt(v.port, 10)`; got != want {
		t.Errorf("formatFieldToCUE = %s, want %s", got, want)
	}
	got = g.formatFieldToCUE(&FormatField{format: "port-%v", args: []FieldValue{FieldRef("port")}})
	if want := `"port-" + strconv.FormatInt(v.port, 10)`; got != want {
		t.Errorf("formatFieldToCUE = %s, want %s", got, want)
	}
	// A %v count that does not match the arguments stays text.
	got = g.formatFieldToCUE(&FormatField{format: "svc-%v-%v", args: []FieldValue{FieldRef("port")}})
	if want := `"svc-%v-%v"`; got != want {
		t.Errorf("formatFieldToCUE = %s, want %s", got, want)
	}
}

func TestFormatFieldToCUETextAfterArgument(t *testing.T) {
	g := &CUEGenerator{}
	// Text after a %v keeps its place after the formatted argument.
	got := g.formatFieldToCUE(&FormatField{format: "svc-%v.local", args: []FieldValue{FieldRef("port")}})
	if want := `"svc-" + strconv.FormatInt(v.port, 10) + ".local"`; got != want {
		t.Errorf("formatFieldToCUE = %s, want %s", got, want)
	}
	// An empty template with no arguments is still a CUE string, not an empty expression.
	got = g.formatFieldToCUE(&FormatField{format: ""})
	if want := `""`; got != want {
		t.Errorf("formatFieldToCUE = %s, want %s", got, want)
	}
}
