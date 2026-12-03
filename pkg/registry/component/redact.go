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

package component

import (
	"github.com/oam-dev/kubevela/pkg/utils"
)

// redactedError is an error whose message has the userinfo of every URL in it
// removed: a registry URL can carry a token, and these errors reach the CLI,
// logs and Application status.
type redactedError struct{ err error }

func (e redactedError) Error() string { return utils.RedactURLUserinfo(e.err.Error()) }

func (e redactedError) Unwrap() error { return e.err }

// redactURLs returns err as it is when its message names no URL userinfo, and
// wrapped in a redactedError otherwise.
func redactURLs(err error) error {
	if err == nil || utils.RedactURLUserinfo(err.Error()) == err.Error() {
		return err
	}
	return redactedError{err: err}
}
