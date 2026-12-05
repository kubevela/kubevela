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

package util

import (
	"strings"
	"testing"
	"time"
)

// A version is stamped in UTC, so one written by the CLI and one by a controller in another
// time zone sort by when they were written.
func TestGenerateVersionIsUTC(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("UTC+10", 10*60*60)
	defer func() { time.Local = local }()

	got := strings.TrimPrefix(GenerateVersion("config"), "config-")
	if len(got) != 17 {
		t.Fatalf("version %q is not a millisecond timestamp", got)
	}
	stamped, err := time.ParseInLocation("20060102150405.000", got[:14]+"."+got[14:], time.UTC)
	if err != nil {
		t.Fatalf("version %q: %v", got, err)
	}
	if d := time.Since(stamped); d < -time.Minute || d > time.Minute {
		t.Fatalf("version %q is %s away from now in UTC", got, d)
	}
}
