package v1

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

// LookupSource echoes its name, so its installed cache key is what the
// scenario checks.
func LookupSource() *defkit.SourceDefinition {
	return defkit.NewSource("lookup").
		Description("Echoes its name, from a DefKit crate.").
		Schema(defkit.String("value")).
		StorageTTL("5m").
		Params(defkit.String("name")).
		TemplateBody("output: value: parameter.name")
}
