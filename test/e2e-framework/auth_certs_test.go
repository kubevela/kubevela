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

package framework

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestAuthCertsAreNotAboutToExpire fails while there is still time to replace
// a committed certificate, before the Helmchart Auth specs start to fail on
// every branch that carries it.
func TestAuthCertsAreNotAboutToExpire(t *testing.T) {
	const minRemaining = 90 * 24 * time.Hour

	paths, err := filepath.Glob(TestDataPath("auth", "certs", "*.crt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no certificates found in testdata/auth/certs")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			block, _ := pem.Decode(data)
			if block == nil {
				t.Fatal("no PEM data found")
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			if time.Until(cert.NotAfter) < minRemaining {
				t.Errorf("certificate expires at %s, less than 90 days from now; regenerate it with testdata/auth/scripts/regenerate.sh",
					cert.NotAfter.Format(time.RFC3339))
			}
		})
	}
}
