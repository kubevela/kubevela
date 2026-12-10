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

package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	webhookCertWaitTimeout  = 60 * time.Second
	webhookCertPollInterval = 1 * time.Second
)

// waitForWebhookCert blocks until tls.crt and tls.key both exist in certDir,
// polling every pollInterval. controller-runtime's webhook server errors
// immediately if these files are missing when the manager starts, and pod
// start order relative to the cert-manager-issued Secret volume landing on
// disk isn't guaranteed, so the manager must not start serving until the
// cert is actually there. It returns early when ctx is done, so a SIGTERM
// during startup is not held up, and on any error other than a missing file.
func waitForWebhookCert(ctx context.Context, certDir string, timeout, pollInterval time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		present, err := certFilesExist(certDir)
		if err != nil {
			return err
		}
		if present {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for webhook serving certificate in %s", timeout, certDir)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// certFilesExist reports whether tls.crt and tls.key are both in certDir. A missing
// file means not yet; any other error is returned with its path.
func certFilesExist(certDir string) (bool, error) {
	for _, name := range []string{"tls.crt", "tls.key"} {
		path := filepath.Join(certDir, name)
		if _, err := os.Stat(path); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return false, nil
			}
			return false, fmt.Errorf("failed to check webhook serving certificate file %s: %w", path, err)
		}
	}
	return true, nil
}
