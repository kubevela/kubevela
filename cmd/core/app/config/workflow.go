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

package config

import (
	"time"

	"github.com/spf13/pflag"
	"k8s.io/klog/v2"

	wfTypes "github.com/kubevela/workflow/pkg/types"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
)

// WorkflowConfig contains workflow engine configuration.
type WorkflowConfig struct {
	MaxWaitBackoffTime         int
	MaxFailedBackoffTime       int
	MaxStepErrorRetryTimes     int
	MaxForEachItems            int
	HTTPDenyConfigTemplateName string
	MaxHTTPTimeout             time.Duration
	MaxHTTPResponseBytes       int64
}

// DefaultMaxHTTPTimeout is --max-workflow-http-timeout's default, and what a non-positive value
// falls back to: zero would leave the requests it bounds (vela/http, ref-objects URLs) with no
// deadline at all.
const DefaultMaxHTTPTimeout = 60 * time.Second

// VelaCoreHTTPDenyConfigTemplate is the vela-core chart ConfigTemplate name and
// discovery label (config.oam.dev/type). Distinct from workflow's
// httpguard.WorkflowHTTPDenyConfigTemplate so dual install owns separate templates.
const VelaCoreHTTPDenyConfigTemplate = "vela-core-http-deny"

// NewWorkflowConfig creates a new WorkflowConfig with defaults.
func NewWorkflowConfig() *WorkflowConfig {
	return &WorkflowConfig{
		MaxWaitBackoffTime:         60,
		MaxFailedBackoffTime:       300,
		MaxStepErrorRetryTimes:     10,
		MaxForEachItems:            50,
		HTTPDenyConfigTemplateName: VelaCoreHTTPDenyConfigTemplate,
		MaxHTTPTimeout:             DefaultMaxHTTPTimeout,
		MaxHTTPResponseBytes:       httpguard.MaxResponseBytes,
	}
}

// AddFlags registers workflow configuration flags.
func (c *WorkflowConfig) AddFlags(fs *pflag.FlagSet) {
	fs.IntVar(&c.MaxWaitBackoffTime,
		"max-workflow-wait-backoff-time",
		c.MaxWaitBackoffTime,
		"Set the max workflow wait backoff time, default is 60")
	fs.IntVar(&c.MaxFailedBackoffTime,
		"max-workflow-failed-backoff-time",
		c.MaxFailedBackoffTime,
		"Set the max workflow failed backoff time, default is 300")
	fs.IntVar(&c.MaxStepErrorRetryTimes,
		"max-workflow-step-error-retry-times",
		c.MaxStepErrorRetryTimes,
		"Set the max workflow step error retry times, default is 10")
	fs.IntVar(&c.MaxForEachItems,
		"max-for-each-items",
		c.MaxForEachItems,
		"Set the max number of items a forEach step may iterate, each of which is recorded in the Application's status, default is 50")
	fs.StringVar(&c.HTTPDenyConfigTemplateName,
		"workflow-http-deny-config-template-name",
		c.HTTPDenyConfigTemplateName,
		"Discover and merge ConfigMaps produced by this ConfigTemplate in the controller namespace")
	fs.DurationVar(&c.MaxHTTPTimeout,
		"max-workflow-http-timeout",
		c.MaxHTTPTimeout,
		"Set the longest timeout a workflow or definition HTTP request may set; a request holds a reconcile worker for its duration")
	fs.Int64Var(&c.MaxHTTPResponseBytes,
		"max-workflow-http-response-bytes",
		c.MaxHTTPResponseBytes,
		"Set the largest response body, in bytes, a workflow or definition HTTP request may read")
}

// SyncToWorkflowGlobals syncs the parsed configuration values to workflow package global variables.
// This should be called after flag parsing to ensure the workflow engine uses the configured values.
//
// NOTE: This method exists for backward compatibility with legacy code that depends on global
// variables in the wfTypes package. The long-term goal should be to refactor the workflow
// package to accept configuration via dependency injection rather than globals.
//
// The flow is: CLI flags -> WorkflowConfig struct fields -> wfTypes globals (via this method)
func (c *WorkflowConfig) SyncToWorkflowGlobals() {
	wfTypes.MaxWorkflowWaitBackoffTime = c.MaxWaitBackoffTime
	wfTypes.MaxWorkflowFailedBackoffTime = c.MaxFailedBackoffTime
	wfTypes.MaxWorkflowStepErrorRetryTimes = c.MaxStepErrorRetryTimes
	wfTypes.MaxForEachItems = c.MaxForEachItems
	if c.MaxHTTPTimeout <= 0 {
		klog.Warningf("max-workflow-http-timeout %s is invalid (must be > 0); using default %s", c.MaxHTTPTimeout, DefaultMaxHTTPTimeout)
		c.MaxHTTPTimeout = DefaultMaxHTTPTimeout
	}
	httpguard.MaxRequestTimeout = c.MaxHTTPTimeout
	httpguard.MaxResponseBytes = c.MaxHTTPResponseBytes
}
