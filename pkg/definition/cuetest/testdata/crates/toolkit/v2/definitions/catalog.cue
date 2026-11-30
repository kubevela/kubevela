catalog: {
	type:        "source"
	description: "The Application's catalog entry"
}
template: {
	schema: {app: string, namespace: string}
	parameter: {}
	output: {
		app:       context.appName
		namespace: context.namespace
	}
}
