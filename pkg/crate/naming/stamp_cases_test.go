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

package naming

import (
	"strings"
	"testing"
)

func TestCheckStampRefusesAFullNameOutsideItsPrefix(t *testing.T) {
	for name, tc := range map[string]struct{ full, want string }{
		"another prefix": {"gcs-v1-bucket", `does not start with "s3-v1-"`},
		"prefix only":    {"s3-v1-", `annotation definition.oam.dev/crate-full-name "s3-v1-" has no name after "s3-v1-"`},
	} {
		t.Run(name, func(t *testing.T) {
			s := stampFor("s3", "v1", "bucket")
			s.FullName = tc.full
			_, err := CheckStamp(s)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
