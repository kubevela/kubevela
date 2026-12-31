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

package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"cuelang.org/go/cue"
	"k8s.io/client-go/rest"

	"github.com/fatih/color"
	"github.com/olekukonko/tablewriter"
	"github.com/pkg/errors"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	corev1 "k8s.io/api/core/v1"
	pkgtypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	"github.com/kubevela/workflow/pkg/cue/model/sets"
	"github.com/kubevela/workflow/pkg/utils"

	commontypes "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	pkgappfile "github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	"github.com/oam-dev/kubevela/pkg/componentdispatch"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/policy"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	types2 "github.com/oam-dev/kubevela/pkg/utils/types"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
	"github.com/oam-dev/kubevela/references/appfile"
	"github.com/oam-dev/kubevela/references/cli/resourcetree"
	references "github.com/oam-dev/kubevela/references/common"
)

// AppDeployStatus represents the status of application during "vela init" and "vela up --wait"
type AppDeployStatus int

// Enums of ApplicationStatus
const (
	appDeployFail AppDeployStatus = iota
	appDeployedHealthy
	appDeployError
)

const (
	trackingInterval = 1 * time.Second
)

// NewAppStatusCommand creates `status` command for showing status
func NewAppStatusCommand(c common.Args, order string, ioStreams cmdutil.IOStreams) *cobra.Command {
	ctx := context.Background()
	var outputFormat string
	var detail bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show status of an application.",
		Long:  "Show status of vela application.",
		Example: `  # Get basic app info
  vela status APP_NAME

  # Show detailed info in tree
  vela status first-vela-app --tree --detail --detail-format list

  # Show pod list
  vela status first-vela-app --pod
  vela status first-vela-app --pod --component express-server --cluster local

  # Show endpoint list
  vela status first-vela-app --endpoint

  # Get raw Application yaml (without managedFields)
  vela status first-vela-app -o yaml

  # Get raw Application status using jsonpath
  vela status first-vela-app -o jsonpath='{.status}'
  
  # Get Application metrics status
  vela status first-vela-app --metrics`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// check args
			argsLength := len(args)
			if argsLength == 0 {
				return fmt.Errorf("please specify an application")
			}
			appName := args[0]
			// get namespace
			namespace, err := GetFlagNamespace(cmd, c)
			if err != nil {
				return err
			}

			if namespace == "" {
				namespace, err = GetNamespaceFromEnv(cmd, c)
				if err != nil {
					return err
				}
			}
			if printTree, err := cmd.Flags().GetBool("tree"); err == nil && printTree {
				return printApplicationTree(c, cmd, appName, namespace)
			}
			if printPod, err := cmd.Flags().GetBool("pod"); err == nil && printPod {
				component, _ := cmd.Flags().GetString("component")
				cluster, _ := cmd.Flags().GetString("cluster")
				f := Filter{
					Component: component,
					Cluster:   cluster,
				}
				return printAppPods(appName, namespace, f, c)
			}

			newClient, err := c.GetClient()
			if err != nil {
				return err
			}

			showEndpoints, err := cmd.Flags().GetBool("endpoint")
			if showEndpoints && err == nil {
				_, err := loadRemoteApplication(newClient, namespace, appName)
				if err != nil {
					return err
				}
				component, _ := cmd.Flags().GetString("component")
				cluster, _ := cmd.Flags().GetString("cluster")
				f := Filter{
					Component: component,
					Cluster:   cluster,
				}
				return printAppEndpoints(ctx, appName, namespace, f, c, false)
			}

			restConf, err := c.GetConfig()
			if err != nil {
				return err
			}

			if showMetrics, err := cmd.Flags().GetBool("metrics"); showMetrics && err == nil {
				return printMetrics(newClient, restConf, appName, namespace)
			}

			if showSources, err := cmd.Flags().GetBool("sources"); showSources && err == nil {
				component, _ := cmd.Flags().GetString("component")
				cluster, _ := cmd.Flags().GetString("cluster")
				return printAppSources(newClient, namespace, appName, Filter{
					Component: component,
					Cluster:   cluster,
				}, outputFormat, cmd.OutOrStdout())
			}

			if showDeps, err := cmd.Flags().GetBool("dependencies"); showDeps && err == nil {
				component, _ := cmd.Flags().GetString("component")
				return printAppDependencies(newClient, namespace, appName, Filter{Component: component}, outputFormat, cmd.OutOrStdout())
			}

			if outputFormat != "" {
				return printRawApplication(context.Background(), c, outputFormat, cmd.OutOrStdout(), namespace, appName)
			}
			return printAppStatus(ctx, newClient, ioStreams, appName, namespace, cmd, c, detail)
		},
		Annotations: map[string]string{
			types.TagCommandOrder: order,
			types.TagCommandType:  types.TypeStart,
		},
	}
	cmd.Flags().StringP("svc", "s", "", "service name")
	cmd.Flags().BoolP("endpoint", "p", false, "show all service endpoints of the application")
	cmd.Flags().StringP("component", "c", "", "filter the endpoints or pods by component name")
	cmd.Flags().StringP("cluster", "", "", "filter the endpoints or pods by cluster name")
	cmd.Flags().BoolP("tree", "t", false, "display the application resources into tree structure")
	cmd.Flags().BoolP("pod", "", false, "show pod list of the application")
	cmd.Flags().BoolVarP(&detail, "detail", "d", false, "display more details in the application like input/output data in context. Note that if you want to show the realtime details of application resources, please use it with --tree")
	cmd.Flags().StringP("detail-format", "", "inline", "the format for displaying details, must be used with --detail. Can be one of inline, wide, list, table, raw.")
	cmd.Flags().StringVarP(&outputFormat, "output", "o", "", "output format, also applies to --sources. One of: (json, yaml, jsonpath)")
	cmd.Flags().BoolP("metrics", "m", false, "show resource quota and consumption metrics of the application")
	cmd.Flags().BoolP("dependencies", "", false, "show what each component depends on: dependsOn, inputs, and the components its property expressions read")
	cmd.Flags().BoolP("sources", "", false, "show what the application read from its declared sources, and which component, trait or workflow step used each value")
	addNamespaceAndEnvArg(cmd)
	return cmd
}

func printAppStatus(_ context.Context, c client.Client, ioStreams cmdutil.IOStreams, appName string, namespace string, cmd *cobra.Command, velaC common.Args, detail bool) error {
	app, err := appfile.LoadApplication(namespace, appName, velaC)
	if err != nil {
		return err
	}
	healthStatusEmoji := emojiSucceed
	if !getAppHealth(app) {
		healthStatusEmoji = emojiFail
	}

	cmd.Printf("About:\n\n")
	table := newUITable()
	table.AddRow("  Name:", cmdutil.SanitizeTerminalLine(appName))
	table.AddRow("  Namespace:", cmdutil.SanitizeTerminalLine(namespace))
	table.AddRow("  Created at:", app.CreationTimestamp.String())
	table.AddRow("  Healthy:", healthStatusEmoji)
	table.AddRow("  Details:", getAppPhaseColor(app.Status.Phase).Sprint(cmdutil.SanitizeTerminalLine(string(app.Status.Phase))))
	if ready := readyConditionText(app); ready != "" {
		table.AddRow("  Ready:", cmdutil.SanitizeTerminalLine(ready))
	}
	cmd.Printf("%s\n\n", table.String())
	if err := printWorkflowStatus(c, ioStreams, appName, namespace, detail); err != nil {
		return err
	}
	if err := loopCheckStatus(c, ioStreams, appName, namespace); err != nil {
		return err
	}
	// After Services: a source feeds components, so it reads as context for what
	// is above it rather than as a preamble to the workflow.
	printSourcesOverview(ioStreams, app)
	return nil
}

func formatEndpoints(endpoints []types2.ServiceEndpoint) [][]string {
	var result [][]string
	result = append(result, []string{"Cluster", "Component", "Ref(Kind/Namespace/Name)", "Endpoint", "Inner"})

	for _, endpoint := range endpoints {
		if endpoint.Cluster == "" {
			endpoint.Cluster = multicluster.ClusterLocalName
		}
		if endpoint.Component == "" {
			endpoint.Component = "-"
		}
		row := []string{endpoint.Cluster, endpoint.Component, fmt.Sprintf("%s/%s/%s", endpoint.Ref.Kind, endpoint.Ref.Namespace, endpoint.Ref.Name), endpoint.String(), fmt.Sprintf("%v", endpoint.Endpoint.Inner)}
		for i := range row {
			row[i] = cmdutil.SanitizeTerminalLine(row[i])
		}
		result = append(result, row)
	}
	return result
}

func printAppEndpoints(ctx context.Context, appName string, namespace string, f Filter, velaC common.Args, skipEmptyTable bool) error {
	endpoints, err := GetServiceEndpoints(ctx, appName, namespace, velaC, f)
	if err != nil {
		return err
	}
	if skipEmptyTable && len(endpoints) == 0 {
		return nil
	}
	fmt.Printf("Please access %s from the following endpoints:\n", appName)
	table := tablewriter.NewWriter(os.Stdout)
	table.SetColWidth(100)

	printablePoints := formatEndpoints(endpoints)
	table.SetHeader(printablePoints[0])
	for i := 1; i < len(printablePoints); i++ {
		table.Append(printablePoints[i])
	}
	table.Render()
	return nil
}

func loadRemoteApplication(c client.Client, ns string, name string) (*v1beta1.Application, error) {
	app := new(v1beta1.Application)
	err := c.Get(context.Background(), client.ObjectKey{
		Namespace: ns,
		Name:      name,
	}, app)
	return app, err
}

// redirectedTypes are the types app names that are redirected to the
// definition replacing them, by kind and type, as its Redirected condition
// lists them: where each is redirected, and whether the redirect is not
// permitted.
func redirectedTypes(app *v1beta1.Application) map[string]string {
	cond := app.Status.GetCondition("Redirected")
	if cond.Status != corev1.ConditionTrue {
		return nil
	}
	out := map[string]string{}
	for _, r := range pkgappfile.ParseRedirects(cond.Message) {
		out[r.Kind+"/"+r.Type] = r.ReplacedBy
		if r.Denied {
			out[r.Kind+"/"+r.Type] += ", not permitted"
		}
	}
	return out
}

// withRedirect is typ, with where it is redirected when it is.
func withRedirect(redirects map[string]string, kind, typ string) string {
	if to, ok := redirects[kind+"/"+typ]; ok {
		return fmt.Sprintf("%s (redirected to %s)", typ, to)
	}
	return typ
}

func getComponentType(app *v1beta1.Application, name string) string {
	for _, c := range app.Spec.Components {
		if c.Name == name {
			return c.Type
		}
	}
	return "unknown"
}

func printWorkflowStatus(c client.Client, ioStreams cmdutil.IOStreams, appName string, namespace string, detail bool) error {
	remoteApp, err := loadRemoteApplication(c, namespace, appName)
	if err != nil {
		return err
	}
	outputs := make(map[string]wfTypesv1alpha1.StepOutputs)
	var v cue.Value
	if detail {
		for _, c := range remoteApp.Spec.Components {
			if c.Outputs != nil {
				outputs[c.Name] = c.Outputs
			}
		}
		if remoteApp.Spec.Workflow != nil {
			for _, s := range remoteApp.Spec.Workflow.Steps {
				if s.Outputs != nil {
					outputs[s.Name] = s.Outputs
				}
				for _, sub := range s.SubSteps {
					if sub.Outputs != nil {
						outputs[sub.Name] = sub.Outputs
					}
				}
			}
		}
		if remoteApp.Status.Workflow != nil && remoteApp.Status.Workflow.ContextBackend != nil {
			ctxBackend := remoteApp.Status.Workflow.ContextBackend
			v, err = utils.GetDataFromContext(context.Background(), ctxBackend.Name, remoteApp.Name, remoteApp.Namespace)
			if err != nil {
				return err
			}
		}
	}
	workflowStatus := remoteApp.Status.Workflow
	if workflowStatus != nil {
		ioStreams.Info("Workflow:\n")
		ioStreams.Infof("  mode: %s\n", cmdutil.SanitizeTerminalLine(workflowStatus.Mode))
		ioStreams.Infof("  finished: %t\n", workflowStatus.Finished)
		ioStreams.Infof("  Suspend: %t\n", workflowStatus.Suspend)
		ioStreams.Infof("  Terminated: %t\n", workflowStatus.Terminated)
		ioStreams.Info("  Steps")
		for _, step := range workflowStatus.Steps {
			printWorkflowStepStatus("    ", step.StepStatus, ioStreams, detail, outputs, v)
			for _, sub := range step.SubStepsStatus {
				printWorkflowStepStatus("      ", sub, ioStreams, detail, outputs, v)
			}
		}
		ioStreams.Infof("\n")
	}
	return nil
}

// indentContinuations indents every line of a multi-line message after the
// first by pad, so a line of the message cannot pass for a field of the
// status printed around it.
func indentContinuations(msg, pad string) string {
	return strings.ReplaceAll(msg, "\n", "\n"+pad)
}

func printWorkflowStepStatus(indent string, step workflowv1alpha1.StepStatus, ioStreams cmdutil.IOStreams, detail bool, outputs map[string]wfTypesv1alpha1.StepOutputs, v cue.Value) {
	ioStreams.Infof("%s- id: %s\n", indent[0:len(indent)-2], cmdutil.SanitizeTerminalLine(step.ID))
	ioStreams.Infof("%sname: %s\n", indent, cmdutil.SanitizeTerminalLine(step.Name))
	ioStreams.Infof("%stype: %s\n", indent, cmdutil.SanitizeTerminalLine(step.Type))
	ioStreams.Infof("%sphase: %s \n", indent, getWfStepColor(step.Phase).Sprint(cmdutil.SanitizeTerminalLine(string(step.Phase))))
	if len(step.Message) > 0 {
		ioStreams.Infof("    message: %s\n", indentContinuations(cmdutil.SanitizeTerminal(step.Message), "        "))
	}
	if detail {
		if len(outputs[step.Name]) > 0 {
			ioStreams.Infof("%soutputs:\n", indent)
			for _, output := range outputs[step.Name] {
				outputValue := v.LookupPath(cue.ParsePath(output.Name))
				if !outputValue.Exists() {
					continue
				}
				s, err := sets.ToString(outputValue)
				if err != nil {
					continue
				}
				indent += "  "
				ioStreams.Infof("%s- name: %s\n", indent[0:len(indent)-2], cmdutil.SanitizeTerminalLine(output.Name))
				ioStreams.Infof("%svalue: %s", indent, cmdutil.SanitizeTerminal(s))
			}
		}
	}
}

func loopCheckStatus(c client.Client, ioStreams cmdutil.IOStreams, appName string, namespace string) error {
	remoteApp, err := loadRemoteApplication(c, namespace, appName)
	if err != nil {
		return err
	}

	// Use the ApplicationRevision spec for component type lookup — it reflects
	// policy-transformed components that were actually deployed.
	specApp := remoteApp
	if remoteApp.Status.LatestRevision != nil && remoteApp.Status.LatestRevision.Name != "" {
		appRev := &v1beta1.ApplicationRevision{}
		if err := c.Get(context.Background(), client.ObjectKey{
			Name:      remoteApp.Status.LatestRevision.Name,
			Namespace: namespace,
		}, appRev); err == nil && appRev.Spec.DecodeError() == nil {
			// An undecodable revision has no components; the live spec is used instead.
			specApp = appRev.Spec.Application.DeepCopy()
		}
	}

	redirects := redirectedTypes(remoteApp)
	if len(remoteApp.Status.Services) > 0 {
		ioStreams.Infof("Services:\n\n")
	}
	for _, comp := range remoteApp.Status.Services {
		compName := comp.Name
		envStat := ""
		if comp.Env != "" {
			envStat = "Env: " + cmdutil.SanitizeTerminalLine(comp.Env)
		}
		if comp.Cluster == "" {
			comp.Cluster = "local"
		}
		ioStreams.Infof("%s", fmt.Sprintf("  - Name: %s  %s\n", cmdutil.SanitizeTerminalLine(compName), envStat))
		ioStreams.Infof("%s", fmt.Sprintf("    Cluster: %s\n", cmdutil.SanitizeTerminalLine(comp.Cluster)))
		if comp.Namespace != "" {
			ioStreams.Infof("%s", fmt.Sprintf("    Namespace: %s\n", cmdutil.SanitizeTerminalLine(comp.Namespace)))
		}
		ioStreams.Infof("    Type: %s\n", cmdutil.SanitizeTerminalLine(withRedirect(redirects, "ComponentDefinition", getComponentType(specApp, compName))))

		var healthEmoji = emojiSucceed
		if !comp.Healthy {
			healthEmoji = emojiFail
		}
		ioStreams.Infof("    Health: %s\n", healthEmoji)
		if comp.Message != "" {
			ioStreams.Infof("      Message: %s\n", indentContinuations(cmdutil.SanitizeTerminal(comp.Message), "        "))
		}
		if len(comp.Details) > 0 {
			ioStreams.Infof("      Status Details: \n")
			for k, v := range comp.Details {
				ioStreams.Infof("        %s: %s\n", cmdutil.SanitizeTerminalLine(k), cmdutil.SanitizeTerminal(v))
			}
		}

		// workload Must found
		if len(comp.Traits) > 0 {
			ioStreams.Infof("    Traits:\n")
		} else {
			ioStreams.Infof("    No trait applied\n")
		}
		for _, tr := range comp.Traits {
			ioStreams.Infof("      %s: %s\n", "Type", cmdutil.SanitizeTerminalLine(withRedirect(redirects, "TraitDefinition", tr.Type)))
			var trHealthEmoji = emojiSucceed
			if !tr.Healthy {
				trHealthEmoji = emojiFail
			}
			ioStreams.Infof("      %s: %s\n", "Health", trHealthEmoji)
			if tr.Message != "" {
				ioStreams.Infof("        %s: %s\n", "Message", cmdutil.SanitizeTerminal(tr.Message))
			}
			if len(tr.Details) > 0 {
				ioStreams.Infof("        %s:\n", "Status Details")
				for k, v := range tr.Details {
					ioStreams.Infof("          %s: %s\n", cmdutil.SanitizeTerminalLine(k), cmdutil.SanitizeTerminal(v))
				}
			}
		}
		ioStreams.Info("")
	}
	return nil
}

func printTrackingDeployStatus(c common.Args, ioStreams cmdutil.IOStreams, appName, namespace string, timeout time.Duration) (AppDeployStatus, error) {
	sDeploy := newTrackingSpinnerWithDelay("Waiting app to be healthy ...", trackingInterval)
	sDeploy.Start()
	defer sDeploy.Stop()
	startTime := time.Now()
TrackDeployLoop:
	for {
		time.Sleep(trackingInterval)
		deployStatus, err := TrackDeployStatus(c, appName, namespace)
		if err != nil {
			return appDeployError, err
		}
		switch deployStatus {
		case commontypes.ApplicationStarting, commontypes.ApplicationRendering, commontypes.ApplicationPolicyGenerating, commontypes.ApplicationRunningWorkflow, commontypes.ApplicationUnhealthy:
			if time.Now().After(startTime.Add(timeout)) {
				ioStreams.Info(red.Sprintf("\n%s Timeout waiting Application to be healthy!", emojiFail))
				return appDeployFail, nil
			}
			continue
		case commontypes.ApplicationWorkflowSuspending, commontypes.ApplicationRunning:
			ioStreams.Info(green.Sprintf("\n%sApplication Deployed Successfully!", emojiSucceed))
			break TrackDeployLoop
		case commontypes.ApplicationWorkflowTerminated, commontypes.ApplicationWorkflowFailed:
			ioStreams.Info(red.Sprintf("\n%sApplication Deployment Failed!", emojiFail))
			ioStreams.Info(red.Sprintf("Please run the following command to check details: \n   vela status %s -n %s\n", appName, namespace))
			return appDeployFail, nil
		case commontypes.ApplicationDeleting:
			ioStreams.Info(red.Sprintf("\n%sApplication is in the deleting process!", emojiFail))
			return appDeployFail, nil
		}
	}
	return appDeployedHealthy, nil
}

// TrackDeployStatus will only check AppConfig is deployed successfully,
func TrackDeployStatus(c common.Args, appName string, namespace string) (commontypes.ApplicationPhase, error) {
	appObj, err := appfile.LoadApplication(namespace, appName, c)
	if err != nil {
		return "", err
	}
	return appObj.Status.Phase, nil
}

func getWfStepColor(phase workflowv1alpha1.WorkflowStepPhase) *color.Color {
	switch phase {
	case workflowv1alpha1.WorkflowStepPhaseSucceeded:
		return green
	case workflowv1alpha1.WorkflowStepPhaseFailed:
		return red
	default:
		return yellow
	}
}

func getAppPhaseColor(appPhase commontypes.ApplicationPhase) *color.Color {
	switch appPhase {
	case commontypes.ApplicationUnhealthy:
		return red
	case commontypes.ApplicationWorkflowSuspending:
		return blue
	case commontypes.ApplicationRunning:
		return green
	default:
		return yellow
	}
}

// readyConditionText is the Application's Ready condition as one line: its
// status alone when True, otherwise followed by the reason and message. It is
// empty when the controller set no Ready condition (before KubeVela 1.12).
func readyConditionText(app *v1beta1.Application) string {
	var cond *condition.Condition
	for i := range app.Status.Conditions {
		if app.Status.Conditions[i].Type == condition.TypeReady {
			cond = &app.Status.Conditions[i]
		}
	}
	if cond == nil {
		return ""
	}
	if cond.Status == corev1.ConditionTrue {
		return string(cond.Status)
	}
	text := string(cond.Status)
	if cond.Reason != "" {
		text += " (" + string(cond.Reason) + ")"
	}
	if cond.Message != "" {
		text += ": " + cond.Message
	}
	return text
}

func getAppHealth(app *v1beta1.Application) bool {
	// Terminal and unhealthy phases must never report as healthy, including when
	// no component services were recorded - a CUE parameter error fails the
	// workflow before any service status is written, and an empty Services list
	// would otherwise be vacuously healthy.
	switch app.Status.Phase {
	case commontypes.ApplicationWorkflowFailed,
		commontypes.ApplicationWorkflowTerminated,
		commontypes.ApplicationUnhealthy,
		commontypes.ApplicationDeleting:
		return false
	default:
		// Other phases (starting/rendering/runningWorkflow/running/...) continue
		// with service and workflow-step health checks below.
	}

	// A failed workflow step (or substep in a step-group) means the app is not
	// healthy, even while the controller is still retrying (phase may still be
	// runningWorkflow).
	if app.Status.Workflow != nil {
		for i := range app.Status.Workflow.Steps {
			step := &app.Status.Workflow.Steps[i]
			if step.Phase == workflowv1alpha1.WorkflowStepPhaseFailed {
				return false
			}
			for j := range step.SubStepsStatus {
				if step.SubStepsStatus[j].Phase == workflowv1alpha1.WorkflowStepPhaseFailed {
					return false
				}
			}
		}
	}

	// No service status yet: cannot claim the application is healthy.
	// This covers intermediate phases and edge cases where phase is running
	// but services were never populated.
	if len(app.Status.Services) == 0 {
		return false
	}

	for _, s := range app.Status.Services {
		if !s.Healthy {
			return false
		}
		for _, t := range s.Traits {
			if !t.Healthy {
				return false
			}
		}
	}
	return true
}

func printApplicationTree(c common.Args, cmd *cobra.Command, appName string, appNs string) error {
	config, err := c.GetConfig()
	if err != nil {
		return err
	}
	config.Wrap(pkgmulticluster.NewTransportWrapper())
	cli, err := c.GetClient()
	if err != nil {
		return err
	}

	app, err := loadRemoteApplication(cli, appNs, appName)
	if err != nil {
		return err
	}
	ctx := context.Background()
	_, currentRT, historyRTs, _, err := appkeeper.ListApplicationResourceTrackers(ctx, cli, app)
	if err != nil {
		return err
	}
	for _, rt := range append([]*v1beta1.ResourceTracker{currentRT}, historyRTs...) {
		if rt != nil {
			rt.Spec.ManagedResources = componentdispatch.ExpandComponents(ctx, cli, rt.Spec.ManagedResources)
		}
	}

	clusterNameMapper, err := multicluster.NewClusterNameMapper(context.Background(), cli)
	if err != nil {
		return errors.Wrapf(err, "failed to get cluster mapper")
	}

	var placements []v1alpha1.PlacementDecision
	af, err := pkgappfile.NewApplicationParser(cli).GenerateAppFile(context.Background(), app)
	if err == nil {
		placements, _ = policy.GetPlacementsFromTopologyPolicies(context.Background(), cli, app.GetNamespace(), af.Policies, true)
	}
	format, _ := cmd.Flags().GetString("detail-format")
	var maxWidth *int
	if w, _, err := term.GetSize(0); err == nil && w > 0 {
		maxWidth = ptr.To(w)
	}
	options := resourcetree.ResourceTreePrintOptions{MaxWidth: maxWidth, Format: format, ClusterNameMapper: clusterNameMapper}
	printDetails, _ := cmd.Flags().GetBool("detail")
	if printDetails {
		msgRetriever, err := resourcetree.RetrieveKubeCtlGetMessageGenerator(config)
		if err != nil {
			return err
		}
		options.DetailRetriever = msgRetriever
	}
	options.PrintResourceTree(cmd.OutOrStdout(), placements, currentRT, historyRTs)
	return nil
}

// printRawApplication prints raw Application in yaml/json/jsonpath (without managedFields).
func printRawApplication(ctx context.Context, c common.Args, format string, out io.Writer, ns, appName string) error {
	var err error
	app := &v1beta1.Application{}

	k8sClient, err := c.GetClient()
	if err != nil {
		return fmt.Errorf("cannot get k8s client: %w", err)
	}

	err = k8sClient.Get(ctx, pkgtypes.NamespacedName{
		Namespace: ns,
		Name:      appName,
	}, app)
	if err != nil {
		return fmt.Errorf("cannot get application %s in namespace %s: %w", appName, ns, err)
	}

	// Set GVK, we need it
	// because the object returned from client.Get() has empty GVK
	// (since the type info is inherent in the typed object, so GVK is empty)
	app.SetGroupVersionKind(v1beta1.ApplicationKindVersionKind)
	str, err := formatApplicationString(format, app)
	if err != nil {
		return err
	}

	_, err = out.Write([]byte(str))
	return err
}

// printMetrics prints the resource num and resource metrics of an application
func printMetrics(c client.Client, conf *rest.Config, appName, appNamespace string) error {
	app := new(v1beta1.Application)
	err := c.Get(context.Background(), client.ObjectKey{
		Name:      appName,
		Namespace: appNamespace,
	}, app)
	if err != nil {
		return err
	}
	metrics, err := references.GetApplicationMetrics(context.Background(), c, conf, app)
	if err != nil {
		return err
	}
	fmt.Println()
	fmt.Printf("Kubernetes Resources created:\n")
	fmt.Printf("    * Number of Pods:             %d\n", metrics.ResourceNum.Pod)
	fmt.Printf("    * Number of Containers:       %d\n", metrics.ResourceNum.Container)
	fmt.Printf("    * Number of Managed Resource: %d\n", metrics.ResourceNum.Subresource)
	fmt.Printf("    * Number of Nodes:            %d\n", metrics.ResourceNum.Node)
	fmt.Printf("    * Number of Clusters:         %d\n", metrics.ResourceNum.Cluster)
	fmt.Println()
	fmt.Printf("Underlying Physical Resoures consumed:\n")
	fmt.Printf("    * Total   CPU(cores):         %d m\n", metrics.Metrics.CPUUsage)
	fmt.Printf("    * Limit   CPU(cores):         %d m\n", metrics.Metrics.CPULimit)
	fmt.Printf("    * Request CPU(cores):         %d m\n", metrics.Metrics.CPURequest)
	fmt.Printf("    * Total   Memory(bytes):      %d Mi\n", metrics.Metrics.MemoryUsage/(1024*1024))
	fmt.Printf("    * Limit   Memory(bytes):      %d Mi\n", metrics.Metrics.MemoryLimit/(1024*1024))
	fmt.Printf("    * Request Memory(bytes):      %d Mi\n", metrics.Metrics.MemoryRequest/(1024*1024))
	fmt.Printf("    * Total   Storage(bytes):     %d Gi\n", metrics.Metrics.Storage/(1024*1024*1024))
	fmt.Println()
	return nil
}
