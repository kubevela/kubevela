import "vela/test"

_cm: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "settings", data: tier: "gold"}
_sa: {apiVersion: "v1", kind: "ServiceAccount", metadata: name: "shop"}

"the first object is the output, as given": test.#ComponentRender & {
	definition: "k8s-objects"
	parameter: objects: [_cm]
	expect: {
		output: _cm
		outputs: {} @exact()
	}
}

"the rest are outputs, numbered from one": test.#ComponentRender & {
	definition: "k8s-objects"
	parameter: objects: [_cm, _sa, {apiVersion: "v1", kind: "ServiceAccount", metadata: name: "worker"}]
	expect: {
		outputs: {
			"objects-1": _sa
			"objects-2": metadata: name: "worker"
		} @exact()
	}
}

_web: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: name: "web"
	spec: {
		replicas: 1
		selector: matchLabels: app: "web"
		template: {
			metadata: labels: app: "web"
			spec: containers: [{name: "web", image: "nginx:1.27"}]
		}
	}
}
_bucket: {apiVersion: "s3.aws.example.com/v1", kind: "Bucket", metadata: name: "photos"}

"healthy once applied, without kstatus": test.#ComponentStatus & {
	definition: "k8s-objects"
	parameter: objects: [_web]
	expect: healthy: true
}

"kstatus waits for a deployment to roll out": test.#ComponentStatus & {
	definition: "k8s-objects"
	parameter: {
		objects: [_web]
		kstatus: enabled: true
	}
	expect: {healthy: false, message: "output (Deployment/web): Replicas: 0/1"}
}

"kstatus is healthy once the deployment is available": test.#ComponentStatus & {
	definition: "k8s-objects"
	parameter: {
		objects: [_web]
		kstatus: enabled: true
	}
	observed: output: status: {
		observedGeneration: 1
		replicas:           1
		updatedReplicas:    1
		readyReplicas:      1
		availableReplicas:  1
		conditions: [{type: "Available", status: "True"}]
	}
	expect: healthy: true
}

"kstatus calls a custom resource with no status healthy": test.#ComponentStatus & {
	definition: "k8s-objects"
	parameter: {
		objects: [_cm, _bucket]
		kstatus: enabled: true
	}
	expect: healthy: true
}

"strict waits for a readiness signal from a custom resource": test.#ComponentStatus & {
	definition: "k8s-objects"
	parameter: {
		objects: [_cm, _bucket]
		kstatus: {enabled: true, strict: true}
	}
	expect: {healthy: false, message: "objects-1 (Bucket/photos): no readiness signal yet"}
}

"strict is satisfied by Ready=True": test.#ComponentStatus & {
	definition: "k8s-objects"
	parameter: {
		objects: [_cm, _bucket]
		kstatus: {enabled: true, strict: true}
	}
	observed: outputs: "objects-1": status: conditions: [{type: "Ready", status: "True"}]
	expect: healthy: true
}

"an excluded object is not checked": test.#ComponentStatus & {
	definition: "k8s-objects"
	parameter: {
		objects: [_cm, _bucket]
		kstatus: {
			enabled: true
			strict:  true
			exclude: [{group: "s3.aws.example.com", kind: "Bucket", name: "photos"}]
		}
	}
	expect: healthy: true
}

"a misspelt kstatus field is refused": test.#ComponentRender & {
	definition: "k8s-objects"
	parameter: {
		objects: [_web]
		kstatus: {enabled: true, strcit: true}
	}
	expect: error: =~"strcit"
}
