// The toolkit crate: two lines of the same tools.
crate:   "toolkit"
version: "1.2.0"
parameter: {
	// legacy keeps line v1 installed beside v2.
	legacy: *true | bool
	// next installs line v2 where the cluster can run it.
	next: *true | bool
}
system: kubernetes: ">=1.28.0"
