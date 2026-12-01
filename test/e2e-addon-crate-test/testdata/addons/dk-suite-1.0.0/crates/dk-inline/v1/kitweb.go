package v1

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

// Kitweb writes a ConfigMap named after the component, recording the
// message and which crate's Go compiled it.
func Kitweb() *defkit.ComponentDefinition {
	message := defkit.String("message")
	return defkit.NewComponent("kitweb").
		Description("A ConfigMap carrying message, from a DefKit crate.").
		Workload("v1", "ConfigMap").
		Params(message).
		Template(func(tpl *defkit.Template) {
			tpl.Output(defkit.NewResource("v1", "ConfigMap").
				Set("metadata.name", defkit.VelaCtx().Name()).
				Set("data.message", message).
				Set("data.compiled", defkit.Lit("dk-inline")))
		})
}
