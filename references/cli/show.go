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
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Masterminds/semver"
	"github.com/pkg/errors"
	"github.com/spf13/cobra"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/system"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
	"github.com/oam-dev/kubevela/pkg/workflow/providers"
	"github.com/oam-dev/kubevela/references/docgen"
)

const (
	// SideBar file name for docsify
	SideBar = "_sidebar.md"
	// NavBar file name for docsify
	NavBar = "_navbar.md"
	// IndexHTML file name for docsify
	IndexHTML = "index.html"
	// CSS file name for custom CSS
	CSS = "custom.css"
	// README file name for docsify
	README = "README.md"
)

const (
	// Port is the port for reference docs website
	Port = ":18081"
	// DefaultWebAddress is the address the reference docs website listens on
	// unless --address says otherwise: loopback only, since the site is for
	// the local browser.
	DefaultWebAddress = "127.0.0.1"
)

var (
	webSite         bool
	generateDocOnly bool
	showFormat      string
	webAddress      string
)

// getShowCommandType returns the appropriate command type based on context.
// When order is empty (used under vela def), it returns TypeDefGeneration.
// Otherwise, it returns TypeStart for the main vela command.
func getShowCommandType(order string) string {
	if order == "" {
		return types.TypeDefGeneration
	}
	return types.TypeStart
}

// getShowCommandOrder returns the appropriate command order based on context.
func getShowCommandOrder(order string) string {
	if order == "" {
		return "5" // Order within Code Generation group
	}
	return order
}

// NewCapabilityShowCommand shows the reference doc for a component type or trait
func NewCapabilityShowCommand(c common.Args, order string, ioStreams cmdutil.IOStreams) *cobra.Command {
	var revision, path, location, i18nPath string
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show the reference doc for a component, trait, policy or workflow.",
		Long:  "Show the reference doc for component, trait, policy or workflow types. 'vela show' equals with 'vela def show'. ",
		Example: `0. Run 'vela show' directly to start a web server for all reference docs.  
1. Generate documentation for ComponentDefinition webservice:
> vela show webservice -n vela-system
2. Generate documentation for local CUE Definition file webservice.cue:
> vela show webservice.cue
3. Generate documentation for local Cloud Resource Definition YAML alibaba-vpc.yaml:
> vela show alibaba-vpc.yaml
4. Specify output format, markdown supported:
> vela show webservice --format markdown
5. Specify a language for output, by default, it's english. You can also load your own translation script:
> vela show webservice --location zh
> vela show webservice --location zh --i18n https://kubevela.io/reference-i18n.json
6. Show doc for a specified revision, it must exist in control plane cluster:
> vela show webservice --revision v1
   A semantic version (spec.version of the definition) selects the matching revision:
> vela show webservice --revision 1.2.3
   A partial version selects the highest matching version (3.1 -> highest 3.1.x, 3 -> highest 3.x.x).
   For a definition that sets spec.version, a bare number (3, v3) is its major version:
> vela show webservice --revision 3.1
> vela show webservice --revision v3
7. Generate docs for all capabilities into folder $HOME/.vela/reference/docs/
> vela show
8. Generate all docs and start a doc server
> vela show --web
9. Start the doc server on the page of a specified revision or version of a definition:
> vela show webservice --web --revision 1.2.3
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			var capabilityName string
			switch {
			case len(args) > 0:
				capabilityName = args[0]
			case revision != "":
				return errors.New("--revision needs a definition name, e.g. vela show webservice --web --revision 1.2.3")
			case !webSite:
				cmd.Println("generating all capability docs into folder '~/.vela/reference/docs/', use '--web' to start a server for browser.")
				generateDocOnly = true
			}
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
			rev, version, err := parseShowRevision(revision)
			if err != nil {
				return err
			}
			if webSite || generateDocOnly {
				return startReferenceDocsSite(ctx, namespace, c, ioStreams, capabilityName, rev, version)
			}
			if path != "" || showFormat == "md" || showFormat == "markdown" {
				return ShowReferenceMarkdown(ctx, c, ioStreams, capabilityName, path, location, i18nPath, namespace, rev, version)
			}
			return ShowReferenceConsole(ctx, c, ioStreams, capabilityName, namespace, location, i18nPath, rev, version)
		},
		Annotations: map[string]string{
			types.TagCommandType:  getShowCommandType(order),
			types.TagCommandOrder: getShowCommandOrder(order),
		},
	}

	cmd.Flags().BoolVarP(&webSite, "web", "", false, "start web doc site")
	cmd.Flags().StringVarP(&webAddress, "address", "", DefaultWebAddress, "the address the --web doc site listens on (port 18081). Defaults to loopback; use 0.0.0.0 to serve every network interface")
	cmd.Flags().StringVarP(&showFormat, "format", "", "", "specify format of output data, by default it's a pretty human readable format, you can specify markdown(md)")
	cmd.Flags().StringVarP(&revision, "revision", "r", "", "Get the specified revision of a definition: a revision number (2, v2) or a semantic version from spec.version (1.2.3, v1.2.3). "+
		"A partial version (3, 3.1) selects the highest matching version; for a definition that sets spec.version, a bare number is its major version. "+
		"With --web, opens the page of that revision. Use def get to list revisions.")
	cmd.Flags().StringVarP(&path, "path", "p", "", "Specify the path for of the doc generated from definition.")
	cmd.Flags().StringVarP(&location, "location", "l", "", "specify the location for of the doc generated from definition, now supported options 'zh', 'en'. ")
	cmd.Flags().StringVarP(&i18nPath, "i18n", "", "https://kubevela.io/reference-i18n.json", "specify the location for of the doc generated from definition, now supported options 'zh', 'en'. ")

	addNamespaceAndEnvArg(cmd)
	cmd.SetOut(ioStreams.Out)
	return cmd
}

func generateWebsiteDocs(capabilities []types.Capability, docsPath string, versionDocs []*docgen.VersionDocs) error {
	if err := generateSideBar(capabilities, docsPath, versionDocs); err != nil {
		return err
	}

	if err := generateNavBar(docsPath); err != nil {
		return err
	}

	if err := generateIndexHTML(docsPath); err != nil {
		return err
	}
	if err := generateCustomCSS(docsPath); err != nil {
		return err
	}

	return generateREADME(capabilities, docsPath)
}

func startReferenceDocsSite(ctx context.Context, ns string, c common.Args, ioStreams cmdutil.IOStreams, capabilityName string, rev int64, version string) error {
	home, err := system.GetVelaHomeDir()
	if err != nil {
		return err
	}
	referenceHome := filepath.Join(home, "reference")

	docsPath := filepath.Join(referenceHome, "docs")
	if _, err := os.Stat(docsPath); err != nil && os.IsNotExist(err) {
		if err := os.MkdirAll(docsPath, 0750); err != nil {
			return err
		}
	}
	capabilities, err := docgen.GetNamespacedCapabilitiesFromCluster(ctx, ns, c, nil)
	if err != nil {
		return err
	}
	// check whether input capability is valid
	var capabilityIsValid bool
	var capabilityType types.CapType
	for _, c := range capabilities {
		if capabilityName == "" {
			capabilityIsValid = true
			break
		}
		if c.Name == capabilityName {
			capabilityIsValid = true
			capabilityType = c.Type
			break
		}
	}
	if !capabilityIsValid {
		return fmt.Errorf("%s is not a valid component, trait, policy or workflow", capabilityName)
	}

	cli, err := c.GetClient()
	if err != nil {
		return err
	}
	ref := &docgen.MarkdownReference{
		ParseReference: docgen.ParseReference{
			Client: cli,
			I18N:   &docgen.En,
		},
	}

	if err := ref.CreateMarkdown(ctx, capabilities, docsPath, true); err != nil {
		return err
	}

	versionDocs, requested, err := createVersionDocs(ctx, ref, c, ioStreams, ns, capabilities, docsPath, capabilityName, capabilityType, rev, version)
	if err != nil {
		return err
	}

	if err = generateWebsiteDocs(capabilities, docsPath, versionDocs); err != nil {
		return err
	}

	if generateDocOnly {
		return nil
	}

	if capabilityType != types.TypeWorkload && capabilityType != types.TypeTrait &&
		capabilityType != types.TypeComponentDefinition && capabilityType != types.TypeWorkflowStep && capabilityType != "" {
		return fmt.Errorf("unsupported type: %v", capabilityType)
	}
	suffix := capabilityName
	pageType := capabilityType
	if requested != nil && requested.Page != "" {
		suffix = requested.Page
		pageType = requested.PageType
	}
	if suffix != "" {
		suffix = "/" + suffix
	}
	listenAddr, browseAddr := referenceDocsAddr(webAddress)
	url := fmt.Sprintf("http://%s/#/%s%s", browseAddr, pageType, suffix)
	server := &http.Server{
		Addr:         listenAddr,
		Handler:      http.FileServer(http.Dir(docsPath)),
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
	}
	server.SetKeepAlivesEnabled(true)
	errCh := make(chan error, 1)

	launch(server, errCh)

	select {
	case err = <-errCh:
		return err
	case <-time.After(time.Second):
		if err := OpenBrowser(url); err != nil {
			ioStreams.Infof("automatically invoking browser failed: %v\nPlease visit %s for reference docs", err, url)
		}
	}

	sc := make(chan os.Signal, 1)
	signal.Notify(sc, syscall.SIGTERM)

	<-sc
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return server.Shutdown(ctx)
}

// createVersionDocs writes the pages for each spec.version of every definition, plus the page --revision
// selects of the named one, and appends the "## Versions" list to the main page of each versioned definition.
// It returns the version pages of the definitions that have any, and those of the named definition.
func createVersionDocs(ctx context.Context, ref *docgen.MarkdownReference, c common.Args, ioStreams cmdutil.IOStreams,
	ns string, capabilities []types.Capability, docsPath, capabilityName string, capabilityType types.CapType,
	rev int64, version string) ([]*docgen.VersionDocs, *docgen.VersionDocs, error) {
	var versionDocs []*docgen.VersionDocs
	var requested *docgen.VersionDocs
	// The same definition can be listed twice (in the requested namespace and in vela-system); handle it once.
	seen := map[string]bool{}
	for _, cp := range capabilities {
		key := string(cp.Type) + "/" + cp.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		isRequested := capabilityName != "" && cp.Name == capabilityName && cp.Type == capabilityType
		r, v := int64(0), ""
		if isRequested {
			r, v = rev, version
		}
		// Look in the namespace the definition was listed from: the capabilities include those of
		// vela-system, which a custom namespace would not find.
		lookupNS := ns
		if cp.Namespace != "" {
			lookupNS = cp.Namespace
		}
		docs, err := ref.CreateVersionMarkdown(ctx, c, lookupNS, cp.Name, cp.Type, docsPath, r, v)
		if err != nil {
			if isRequested {
				return nil, nil, err
			}
			// One definition with broken revisions must not stop the docs of all the others.
			ioStreams.Infof("skipping the version pages of %s %s: %v\n", cp.Type, cp.Name, err)
			continue
		}
		if isRequested {
			requested = docs
		}
		if len(docs.Versions) == 0 && docs.Page == "" {
			continue
		}
		if err := appendVersionsSection(docsPath, docs); err != nil {
			if isRequested {
				return nil, nil, err
			}
			// As above: one main page that cannot take the list must not stop the docs of all the others.
			// Its version pages are written, so the sidebar still lists them.
			ioStreams.Infof("skipping the versions list of %s %s: %v\n", cp.Type, cp.Name, err)
		}
		versionDocs = append(versionDocs, docs)
	}
	// The named definition's type is taken from capabilities, so it is always matched above. Should it
	// not be, fail rather than open its main page for a --revision that was never looked up.
	if capabilityName != "" && requested == nil {
		return nil, nil, fmt.Errorf("%s %s is not among the definitions found", capabilityType, capabilityName)
	}
	return versionDocs, requested, nil
}

// referenceDocsAddr returns the address the docs server listens on for host
// (loopback when host is empty) and the address the browser is pointed at
// (loopback of the same IP family when host is a wildcard address). A
// bracketed IPv6 host such as [::1] is accepted.
func referenceDocsAddr(host string) (listen, browse string) {
	port := strings.TrimPrefix(Port, ":")
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "" {
		host = DefaultWebAddress
	}
	listen = net.JoinHostPort(host, port)
	browse = listen
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		loopback := DefaultWebAddress
		if ip.To4() == nil {
			// An IPv6 wildcard may be an IPv6-only listener.
			loopback = net.IPv6loopback.String()
		}
		browse = net.JoinHostPort(loopback, port)
	}
	return listen, browse
}

func launch(server *http.Server, errChan chan<- error) {
	go func() {
		err := server.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errChan <- err
		}
	}()
}

// appendVersionsSection adds the "## Versions" list to the end of the main page of a definition with spec.version.
func appendVersionsSection(docsPath string, docs *docgen.VersionDocs) error {
	section := docs.VersionsMarkdown()
	if section == "" {
		return nil
	}
	mainPage := filepath.Join(docsPath, string(docs.Type), docs.Name+".md")
	f, err := os.OpenFile(filepath.Clean(mainPage), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(section); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// generateSideBar writes the docsify sidebar; versionDocs adds the version pages of each definition under its entry.
func generateSideBar(capabilities []types.Capability, docsPath string, versionDocs []*docgen.VersionDocs) error {
	sideBar := filepath.Join(docsPath, SideBar)
	components, traits, workflowSteps, policies := getDefinitions(capabilities)
	f, err := os.Create(sideBar) // nolint
	if err != nil {
		return err
	}

	defer func() {
		_ = f.Close()
	}()

	if _, err := f.WriteString("- Components Types\n"); err != nil {
		return err
	}

	for _, c := range components {
		if err := writeSideBarEntry(f, c, types.TypeComponentDefinition, versionDocs); err != nil {
			return err
		}
	}
	if _, err := f.WriteString("- Traits\n"); err != nil {
		return err
	}
	for _, t := range traits {
		if err := writeSideBarEntry(f, t, types.TypeTrait, versionDocs); err != nil {
			return err
		}
	}
	if _, err := f.WriteString("- Workflow Steps\n"); err != nil {
		return err
	}
	for _, t := range workflowSteps {
		if err := writeSideBarEntry(f, t, types.TypeWorkflowStep, versionDocs); err != nil {
			return err
		}
	}

	if _, err := f.WriteString("- Policies\n"); err != nil {
		return err
	}
	for _, t := range policies {
		if err := writeSideBarEntry(f, t, types.TypePolicy, versionDocs); err != nil {
			return err
		}
	}
	return nil
}

func writeSideBarEntry(f *os.File, name string, capType types.CapType, versionDocs []*docgen.VersionDocs) error {
	if _, err := fmt.Fprintf(f, "  - [%s](%s/%s.md)\n", name, capType, name); err != nil {
		return err
	}
	// The pages listed under this entry. Definitions of other types can share the name, so the
	// page --revision resolved to can also be a version page of this entry: list each page once.
	listed := map[string]bool{}
	for _, docs := range versionDocs {
		if docs.Name != name || docs.Type != capType {
			continue
		}
		for _, v := range docs.Versions {
			page := docgen.VersionPageName(name, v)
			if _, err := fmt.Fprintf(f, "    - [%s](%s/%s.md)\n", v, capType, page); err != nil {
				return err
			}
			listed[page] = true
		}
	}
	for _, docs := range versionDocs {
		if docs.Name != name {
			continue
		}
		// The page --revision resolved to can be of another type with the same name, or a
		// revision number without spec.version; list it under its own entry so it is reachable.
		if docs.Page != "" && docs.PageType == capType && !listed[docs.Page] {
			listed[docs.Page] = true
			label := strings.TrimPrefix(docs.Page, name+"-v")
			if _, err := fmt.Fprintf(f, "    - [%s](%s/%s.md)\n", label, capType, docs.Page); err != nil {
				return err
			}
		}
	}
	return nil
}

func generateNavBar(docsPath string) error {
	sideBar := filepath.Join(docsPath, NavBar)
	_, err := os.Create(sideBar) // nolint
	if err != nil {
		return err
	}
	return nil
}

func generateIndexHTML(docsPath string) error {
	indexHTML := `
<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8">
  <title>KubeVela Reference Docs</title>
  <meta http-equiv="X-UA-Compatible" content="IE=edge,chrome=1" />
  <meta name="description" content="Description">
  <meta name="viewport" content="width=device-width, initial-scale=1.0, minimum-scale=1.0">
  <link rel="stylesheet" href="//cdn.jsdelivr.net/npm/docsify@4/lib/themes/vue.css">
  <link rel="stylesheet" href="//cdn.jsdelivr.net/npm/docsify-sidebar-collapse/dist/sidebar.min.css" />
  <link rel="stylesheet" href="./custom.css">
</head>
<body>
  <div id="app"></div>
  <script>
    window.$docsify = {
      name: 'KubeVela Customized Reference Docs',
      loadSidebar: true,
      loadNavbar: true,
      subMaxLevel: 1,
      alias: {
        '/_sidebar.md': '/_sidebar.md',
        '/_navbar.md': '/_navbar.md'
      },
      formatUpdated: '{MM}/{DD}/{YYYY} {HH}:{mm}:{ss}',
    }
  </script>
  <!-- Docsify v4 -->
  <script src="//cdn.jsdelivr.net/npm/docsify@4"></script>
  <script src="//cdn.jsdelivr.net/npm/docsify/lib/docsify.min.js"></script>
  <!-- docgen -->
  <script src="//cdn.jsdelivr.net/npm/docsify-sidebar-collapse/dist/docsify-sidebar-collapse.min.js"></script>
</body>
</html>
`
	return os.WriteFile(filepath.Join(docsPath, IndexHTML), []byte(indexHTML), 0600)
}

func generateCustomCSS(docsPath string) error {
	css := `
body {
    overflow: auto !important;
}`
	return os.WriteFile(filepath.Join(docsPath, CSS), []byte(css), 0600)
}

func generateREADME(capabilities []types.Capability, docsPath string) error {
	readmeMD := filepath.Join(docsPath, README)
	f, err := os.Create(readmeMD) // nolint
	if err != nil {
		return err
	}
	if _, err := f.WriteString("# KubeVela Reference Docs for Component Types, Traits and WorkflowSteps\n" +
		"Click the navigation bar on the left or the links below to look into the detailed reference of a Workload type, Trait or Workflow Step.\n"); err != nil {
		return err
	}

	workloads, traits, workflowSteps, policies := getDefinitions(capabilities)

	if _, err := f.WriteString("## Component Types\n"); err != nil {
		return err
	}

	for _, w := range workloads {
		if _, err := fmt.Fprintf(f, "  - [%s](%s/%s.md)\n", w, types.TypeComponentDefinition, w); err != nil {
			return err
		}
	}
	if _, err := f.WriteString("## Traits\n"); err != nil {
		return err
	}

	for _, t := range traits {
		if _, err := fmt.Fprintf(f, "  - [%s](%s/%s.md)\n", t, types.TypeTrait, t); err != nil {
			return err
		}
	}

	if _, err := f.WriteString("## Workflow Steps\n"); err != nil {
		return err
	}
	for _, t := range workflowSteps {
		if _, err := fmt.Fprintf(f, "  - [%s](%s/%s.md)\n", t, types.TypeWorkflowStep, t); err != nil {
			return err
		}
	}

	if _, err := f.WriteString("## Policies\n"); err != nil {
		return err
	}
	for _, t := range policies {
		if _, err := fmt.Fprintf(f, "  - [%s](%s/%s.md)\n", t, types.TypePolicy, t); err != nil {
			return err
		}
	}

	return nil
}

func getDefinitions(capabilities []types.Capability) ([]string, []string, []string, []string) {
	var components, traits, workflowSteps, policies []string
	for _, c := range capabilities {
		switch c.Type {
		case types.TypeComponentDefinition:
			components = append(components, c.Name)
		case types.TypeTrait:
			traits = append(traits, c.Name)
		case types.TypeWorkflowStep:
			workflowSteps = append(workflowSteps, c.Name)
		case types.TypePolicy:
			policies = append(policies, c.Name)
		case types.TypeWorkload:
		default:
		}
	}
	return components, traits, workflowSteps, policies
}

// ShowReferenceConsole will show capability reference in console
func ShowReferenceConsole(ctx context.Context, c common.Args, ioStreams cmdutil.IOStreams, capabilityName string, ns, location, i18nPath string, rev int64, version string) error {
	cli, err := c.GetClient()
	if err != nil {
		return err
	}
	// The vela providers compiler, not the upstream default: a definition
	// importing vela/registry or vela/velaconfig cannot have its parameters
	// extracted without it, and fails with "parameter not exist".
	ref := &docgen.ConsoleReference{Compiler: providers.DefaultCompiler.Get()}
	paserRef, err := genRefParser(capabilityName, ns, location, i18nPath, rev, version)
	if err != nil {
		return err
	}
	paserRef.Client = cli
	ref.ParseReference = paserRef
	return ref.Show(ctx, c, ioStreams, capabilityName, ns, rev)
}

// ShowReferenceMarkdown will show capability in "markdown" format
func ShowReferenceMarkdown(ctx context.Context, c common.Args, ioStreams cmdutil.IOStreams, capabilityNameOrPath, outputPath, location, i18nPath, ns string, rev int64, version string) error {
	cli, err := c.GetClient()
	if err != nil {
		return err
	}
	ref := &docgen.MarkdownReference{}
	parseRef, err := genRefParser(capabilityNameOrPath, ns, location, i18nPath, rev, version)
	if err != nil {
		return err
	}
	parseRef.Client = cli
	ref.ParseReference = parseRef
	if err := ref.GenerateReferenceDocs(ctx, c, outputPath); err != nil {
		return errors.Wrap(err, "failed to generate reference docs")
	}
	if outputPath != "" {
		ioStreams.Infof("Generated docs in %s for %s in %s/%s.md\n", ref.I18N, capabilityNameOrPath, outputPath, ref.DefinitionName)
	}
	return nil
}

// parseShowRevision parses the --revision flag. A plain integer, optionally prefixed
// with "v" (2, v2), is a DefinitionRevision number, or the major version of a definition
// that sets spec.version. A dotted semantic version (1.2.3, v1.2.3) selects the revision
// whose definition has that spec.version; a partial one (3.1) the highest matching version.
func parseShowRevision(s string) (int64, string, error) {
	if s == "" {
		return 0, "", nil
	}
	trimmed := strings.TrimPrefix(s, "v")
	// Check for an integer first: semver also accepts "2", but a bare number must
	// stay a revision number for backward compatibility.
	if rev, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		return rev, "", nil
	}
	// semver.NewVersion accepts its own optional "v" prefix, so reject a second
	// one here ("vv1.2.3") to allow only 1.2.3 or v1.2.3.
	// A partial version (3.1) is numbers only: no pre-release or build suffix.
	if i := strings.IndexAny(trimmed, "-+"); i >= 0 && strings.Count(trimmed[:i], ".") < 2 {
		return 0, "", fmt.Errorf("invalid revision %q, use a revision number (2, v2) or a semantic version (1.2.3, v1.2.3)", s)
	}
	if strings.Contains(trimmed, ".") && !strings.HasPrefix(trimmed, "v") {
		if _, err := semver.NewVersion(trimmed); err == nil {
			return 0, trimmed, nil
		}
	}
	return 0, "", fmt.Errorf("invalid revision %q, use a revision number (2, v2) or a semantic version (1.2.3, v1.2.3)", s)
}

func genRefParser(capabilityNameOrPath, ns, location, i18nPath string, rev int64, version string) (docgen.ParseReference, error) {
	ref := docgen.ParseReference{}
	if location != "" {
		docgen.LoadI18nData(i18nPath)
	}
	if strings.HasSuffix(capabilityNameOrPath, ".yaml") || strings.HasSuffix(capabilityNameOrPath, ".cue") {
		// read from local file
		localFilePath := capabilityNameOrPath
		fileName := filepath.Base(localFilePath)
		ref.DefinitionName = strings.TrimSuffix(strings.TrimSuffix(fileName, ".yaml"), ".cue")
		ref.Local = &docgen.FromLocal{Paths: []string{localFilePath}}
	} else {
		ref.DefinitionName = capabilityNameOrPath
		ref.Remote = &docgen.FromCluster{Namespace: ns, Rev: rev, Version: version}
	}
	switch strings.ToLower(location) {
	case "zh", "cn", "chinese":
		ref.I18N = &docgen.Zh
	case "", "en", "english":
		ref.I18N = &docgen.En
	default:
		return ref, fmt.Errorf("unknown location %s for i18n translation", location)
	}
	return ref, nil
}

// OpenBrowser will open browser by url in different OS system
// nolint:gosec
func OpenBrowser(url string) error {
	var err error
	switch runtime.GOOS {
	case "linux":
		err = exec.Command("xdg-open", url).Start()
	case "windows":
		err = exec.Command("cmd", "/C", "start", url).Run()
	case "darwin":
		err = exec.Command("open", url).Start()
	default:
		err = fmt.Errorf("unsupported platform")
	}
	return err
}
