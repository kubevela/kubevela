// mod-kit is a published crate whose lines name modules. mod-import has no
// crate of its own: each line under modules names the module it installs as,
// so the addon installs a crate mod-import at the addon's version.
imports: [{
	crate:    "mod-kit"
	registry: "e2e-crates"
	version:  "1.0.0"
}, {
	crate: "mod-import"
	modules: {
		v1: {name: "mod-defs", version: "1.0.0", registry: "e2e-crates"}
		v2: {name: "mod-defs", version: "2.0.0", registry: "e2e-crates"}
	}
}]
