// mod-kit is a published crate whose lines name modules. mod-import has no
// crate of its own: each source names a module and the apiLine it installs
// as, so the addon installs a crate mod-import at the addon's version.
imports: [{
	crate: "mod-kit"
	sources: [{registry: "e2e-crates", version: "1.0.0"}]
}, {
	crate: "mod-import"
	sources: [
		{name: "mod-defs", version: "1.0.0", apiLine: "v1", registry: "e2e-crates"},
		{name: "mod-defs", version: "2.0.0", apiLine: "v2", registry: "e2e-crates"},
	]
}]
