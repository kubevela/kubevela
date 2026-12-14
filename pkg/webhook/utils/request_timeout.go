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

package utils

import (
	"context"
	"net/http"
	"time"

	ctrlwebhook "sigs.k8s.io/controller-runtime/pkg/webhook"
)

// maxAPIServerTimeout is the longest timeout the API server sends: a webhook's timeoutSeconds is
// at most 30.
const maxAPIServerTimeout = 30 * time.Second

// WithAPIServerTimeout gives each admission request the deadline the API server set for it.
// The API server calls a webhook with ?timeout=<the webhook's timeoutSeconds> and gives up
// once it passes, but controller-runtime hands the handler a context without a deadline, so
// the evaluation guard would otherwise assume the default 10s. With the deadline on the
// context, a guarded evaluation waits for its child slot and runs only within the time the API
// server still allows, and a request that cannot fit is refused with the guard's own message
// rather than failing at the API server as a webhook timeout. A missing or invalid timeout
// leaves the request as it was; an earlier deadline the request already has is kept. A timeout
// over maxAPIServerTimeout is cut to it: only a caller that reaches the webhook port directly
// sends one, and it would hold the request's slot and render waits that long.
func WithAPIServerTimeout(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d, err := time.ParseDuration(r.URL.Query().Get("timeout")); err == nil && d > 0 {
			if d > maxAPIServerTimeout {
				d = maxAPIServerTimeout
			}
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			r = r.WithContext(ctx)
		}
		h.ServeHTTP(w, r)
	})
}

// ServerWithAPIServerTimeout returns s with every handler registered on it wrapped by
// WithAPIServerTimeout, so each webhook's requests carry the API server's deadline.
func ServerWithAPIServerTimeout(s ctrlwebhook.Server) ctrlwebhook.Server {
	return apiServerTimeoutServer{Server: s}
}

type apiServerTimeoutServer struct {
	ctrlwebhook.Server
}

// Register registers hook on the wrapped server, with the API server's deadline applied.
func (s apiServerTimeoutServer) Register(path string, hook http.Handler) {
	s.Server.Register(path, WithAPIServerTimeout(hook))
}
