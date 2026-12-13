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

package applicationrevision

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/pflag"
)

// AddWritersFlag adds --revision-writers to fs, setting target. The value is read as CSV, as
// a string slice flag is, so a quoted entry may hold a comma. Each entry is a user name, or
// group: and a group name, with no surrounding space; any other entry is refused when the flag
// is parsed, as it could never match a writer.
func AddWritersFlag(fs *pflag.FlagSet, target *[]string) {
	fs.Var(&writersValue{target: target}, "revision-writers",
		"Users, or groups as group:<name>, besides vela-core that may create ApplicationRevisions or change their spec, owner references, labels or annotations, such as a backup tool's service account that restores them.")
}

type writersValue struct {
	target *[]string
	set    bool
}

func (w *writersValue) Set(s string) error {
	entries, err := csv.NewReader(strings.NewReader(s)).Read()
	if errors.Is(err, io.EOF) {
		entries, err = nil, nil // an empty value lists no one
	}
	if err != nil {
		return fmt.Errorf("%q is not a comma-separated list: %w", s, err)
	}
	var parsed []string
	for _, e := range entries {
		switch name, isGroup := strings.CutPrefix(e, groupPrefix); {
		case e == "":
			return fmt.Errorf("an empty entry in %q", s)
		case strings.TrimSpace(e) != e:
			return fmt.Errorf("entry %q has surrounding space", e)
		case isGroup && (name == "" || strings.TrimSpace(name) != name):
			return fmt.Errorf("entry %q names no group", e)
		}
		parsed = append(parsed, e)
	}
	if !w.set {
		*w.target = nil
		w.set = true
	}
	*w.target = append(*w.target, parsed...)
	return nil
}

func (w *writersValue) String() string {
	if w.target == nil {
		return "[]"
	}
	var b strings.Builder
	cw := csv.NewWriter(&b)
	_ = cw.Write(*w.target)
	cw.Flush()
	return "[" + strings.TrimSuffix(b.String(), "\n") + "]"
}

func (w *writersValue) Type() string { return "strings" }
