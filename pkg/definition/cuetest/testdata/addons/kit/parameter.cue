parameter: {
	// +usage=Install the extra trait.
	extras: *false | bool
	// +usage=Install the gadget line of kit-inline.
	gadgets: *false | bool
	// +usage=Whether the extras use the cluster's Gateway or one the addon installs.
	gateway: *"existing" | "install"
	// +usage=The tier the addon's crates install for.
	tier: *"standard" | "premium"
}
