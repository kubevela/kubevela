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
	"fmt"
	"strings"

	"github.com/spf13/pflag"
)

// AddWritersFlag adds --revision-writers to fs, setting target. Each entry is a user name, or
// group: and a group name, with no surrounding space; any other entry is refused when the flag
// is parsed, as it could never match a writer.
func AddWritersFlag(fs *pflag.FlagSet, target *[]string) {
	fs.Var(&writersValue{target: target}, "revision-writers",
		"Users, or groups as group:<name>, besides vela-core that may create ApplicationRevisions or change their spec, owner references or app.oam.dev/* labels, such as a backup tool's service account that restores them.")
}

type writersValue struct {
	target *[]string
	set    bool
}

func (w *writersValue) Set(s string) error {
	var parsed []string
	for _, e := range strings.Split(s, ",") {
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
	return "[" + strings.Join(*w.target, ",") + "]"
}

func (w *writersValue) Type() string { return "strings" }
