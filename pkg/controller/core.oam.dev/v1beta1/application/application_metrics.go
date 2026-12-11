/*
Copyright 2021 The KubeVela Authors.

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

package application

import (
	"context"

	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/monitor/metrics"
)

// HealthStatus represents the health status of an application
type HealthStatus struct {
	Healthy        bool
	HealthyCount   int
	UnhealthyCount int
}

// updateMetricsAndLog updates Prometheus metrics and logs application status with service details
func (r *Reconciler) updateMetricsAndLog(ctx context.Context, app *v1beta1.Application) {
	healthStatus := calculateHealthStatus(app.Status.Services)

	updateHealthMetric(app, healthStatus.Healthy)
	updatePhaseMetrics(app)

	specApp := app
	if app.Status.LatestRevision != nil && app.Status.LatestRevision.Name != "" {
		appRev := &v1beta1.ApplicationRevision{}
		// A revision whose compressed spec could not be decoded has no components; the live
		// spec describes the services better than nothing.
		if err := r.Get(ctx, client.ObjectKey{Name: app.Status.LatestRevision.Name, Namespace: app.Namespace}, appRev); err == nil && appRev.Spec.DecodeError() == nil {
			specApp = appRev.Spec.Application.DeepCopy()
		}
	}

	workflowStatus := buildWorkflowStatus(app.Status.Workflow)
	serviceDetails := buildServiceDetails(specApp, app.Status.Services)
	policyDetails := buildAppliedPoliciesLog(app.Status.AppliedApplicationPolicies)
	logApplicationStatus(app, healthStatus, workflowStatus, serviceDetails, policyDetails)
}

// calculateHealthStatus calculates the health status from services
func calculateHealthStatus(services []common.ApplicationComponentStatus) HealthStatus {
	status := HealthStatus{
		Healthy: true,
	}

	for _, svc := range services {
		if svc.Healthy {
			status.HealthyCount++
		} else {
			status.UnhealthyCount++
			status.Healthy = false
		}
	}

	return status
}

// deleteApplicationMetrics removes the per-application status series of a deleted Application.
// Their labels are the Application's name and namespace, which its author chooses, so series
// left behind by deleted Applications would grow the registry and /metrics without bound.
func deleteApplicationMetrics(name, namespace string) {
	metrics.ApplicationHealthStatus.DeleteLabelValues(name, namespace)
	metrics.ApplicationPhase.DeleteLabelValues(name, namespace)
	metrics.WorkflowPhase.DeleteLabelValues(name, namespace)
}

// updateHealthMetric updates the application health status metric
func updateHealthMetric(app *v1beta1.Application, healthy bool) {
	healthValue := float64(1)
	if !healthy {
		healthValue = float64(0)
	}

	metrics.ApplicationHealthStatus.WithLabelValues(
		app.Name,
		app.Namespace,
	).Set(healthValue)
}

// updatePhaseMetrics updates the application and workflow phase metrics
func updatePhaseMetrics(app *v1beta1.Application) {
	metrics.ApplicationPhase.WithLabelValues(
		app.Name,
		app.Namespace,
	).Set(appPhaseToNumeric(app.Status.Phase))

	if app.Status.Workflow != nil && app.Status.Workflow.Phase != "" {
		metrics.WorkflowPhase.WithLabelValues(
			app.Name,
			app.Namespace,
		).Set(workflowPhaseToNumeric(app.Status.Workflow.Phase))
	}
}

// buildWorkflowStatus builds workflow status information for logging
func buildWorkflowStatus(workflow *common.WorkflowStatus) map[string]interface{} {
	if workflow == nil {
		return make(map[string]interface{})
	}

	return map[string]interface{}{
		"app_revision": workflow.AppRevision,
		"finished":     workflow.Finished,
		"phase":        workflow.Phase,
		"message":      workflow.Message,
	}
}

// getComponentType looks up the component type from the application spec
func getComponentType(app *v1beta1.Application, componentName string) string {
	for _, comp := range app.Spec.Components {
		if comp.Name == componentName {
			return comp.Type
		}
	}
	return ""
}

// buildServiceDetails builds service details for logging
func buildServiceDetails(app *v1beta1.Application, services []common.ApplicationComponentStatus) []map[string]interface{} {
	serviceDetails := make([]map[string]interface{}, 0, len(services))

	for _, svc := range services {
		svcDetails := map[string]interface{}{
			"name":      svc.Name,
			"type":      getComponentType(app, svc.Name),
			"namespace": svc.Namespace,
			"cluster":   svc.Cluster,
			"healthy":   svc.Healthy,
			"message":   svc.Message,
		}
		if len(svc.Details) > 0 {
			svcDetails["details"] = svc.Details
		}
		if len(svc.Traits) > 0 {
			traits := make([]map[string]interface{}, 0, len(svc.Traits))
			for _, trait := range svc.Traits {
				traitDetails := map[string]interface{}{
					"type":    trait.Type,
					"healthy": trait.Healthy,
				}
				if trait.Message != "" {
					traitDetails["message"] = trait.Message
				}
				if len(trait.Details) > 0 {
					traitDetails["details"] = trait.Details
				}
				traits = append(traits, traitDetails)
			}
			svcDetails["traits"] = traits
		}
		serviceDetails = append(serviceDetails, svcDetails)
	}

	return serviceDetails
}

// buildAppliedPoliciesLog builds a summary of applied application policies for logging.
func buildAppliedPoliciesLog(policies []common.AppliedApplicationPolicy) []map[string]interface{} {
	if len(policies) == 0 {
		return nil
	}
	result := make([]map[string]interface{}, 0, len(policies))
	for _, p := range policies {
		entry := map[string]interface{}{
			"name":    p.Name,
			"type":    p.Type,
			"source":  p.Source,
			"applied": p.Applied,
		}
		if p.Error {
			entry["error"] = true
		}
		if p.Message != "" {
			entry["message"] = p.Message
		}
		if p.SpecModified || p.LabelsCount > 0 || p.AnnotationsCount > 0 || p.HasContext {
			entry["spec_modified"] = p.SpecModified
			entry["labels_count"] = p.LabelsCount
			entry["annotations_count"] = p.AnnotationsCount
			entry["has_context"] = p.HasContext
		}
		if p.DefinitionRevisionName != "" {
			entry["definition_revision"] = p.DefinitionRevisionName
			entry["revision"] = p.Revision
		}
		result = append(result, entry)
	}
	return result
}

// logApplicationStatus logs the application status with structured data
func logApplicationStatus(app *v1beta1.Application, healthStatus HealthStatus, workflowStatus map[string]interface{}, serviceDetails []map[string]interface{}, policyDetails []map[string]interface{}) {
	statusDetails := map[string]interface{}{
		"app_uid":   app.UID,
		"app_name":  app.Name,
		"version":   app.ResourceVersion,
		"namespace": app.Namespace,
		"labels":    app.Labels,
		"status": map[string]interface{}{
			"phase":                    string(app.Status.Phase),
			"healthy":                  healthStatus.Healthy,
			"healthy_services_count":   healthStatus.HealthyCount,
			"unhealthy_services_count": healthStatus.UnhealthyCount,
			"services":                 serviceDetails,
			"workflow":                 workflowStatus,
			"policies":                 policyDetails,
		},
	}

	klog.InfoS("application update",
		"app_uid", app.UID,
		"app_name", app.Name,
		"namespace", app.Namespace,
		"phase", string(app.Status.Phase),
		"healthy", healthStatus.Healthy,
		"data", statusDetails,
	)
}

// appPhaseToNumeric converts application phase to numeric value for metrics
func appPhaseToNumeric(phase common.ApplicationPhase) float64 {
	switch phase {
	case common.ApplicationStarting:
		return 0
	case common.ApplicationRunning:
		return 1
	case common.ApplicationRendering:
		return 2
	case common.ApplicationPolicyGenerating:
		return 3
	case common.ApplicationRunningWorkflow:
		return 4
	case common.ApplicationWorkflowSuspending:
		return 5
	case common.ApplicationWorkflowTerminated:
		return 6
	case common.ApplicationWorkflowFailed:
		return 7
	case common.ApplicationUnhealthy:
		return 8
	case common.ApplicationDeleting:
		return 9
	default:
		return -1
	}
}

// workflowPhaseToNumeric converts workflow phase to numeric value for metrics
func workflowPhaseToNumeric(phase workflowv1alpha1.WorkflowRunPhase) float64 {
	switch phase {
	case workflowv1alpha1.WorkflowStateInitializing:
		return 0
	case workflowv1alpha1.WorkflowStateSucceeded:
		return 1
	case workflowv1alpha1.WorkflowStateExecuting:
		return 2
	case workflowv1alpha1.WorkflowStateSuspending:
		return 3
	case workflowv1alpha1.WorkflowStateTerminated:
		return 4
	case workflowv1alpha1.WorkflowStateFailed:
		return 5
	case workflowv1alpha1.WorkflowStateSkipped:
		return 6
	default:
		return -1
	}
}
