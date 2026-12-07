LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p $(LOCALBIN)
GOLANGCILINT_VERSION ?= 2.14.0
GLOBAL_GOLANGCILINT := $(shell which golangci-lint)
GOBIN_GOLANGCILINT:= $(shell which $(GOBIN)/golangci-lint)
ENVTEST_K8S_VERSION = 1.37.0
ENVTEST ?= $(LOCALBIN)/setup-envtest
# Keep in step with the env-setup action, which installs the same version in CI.
ENVTEST_VERSION ?= v0.25.2

.PHONY: golangci
golangci:
ifeq ($(shell $(GLOBAL_GOLANGCILINT) version --short), $(GOLANGCILINT_VERSION))
	@$(OK) golangci-lint is already installed
GOLANGCILINT=$(GLOBAL_GOLANGCILINT)
else ifeq ($(shell $(GOBIN_GOLANGCILINT) version --short), $(GOLANGCILINT_VERSION))
	@$(OK) golangci-lint is already installed
GOLANGCILINT=$(GOBIN_GOLANGCILINT)
else
	@{ \
	set -e ;\
	echo 'installing golangci-lint-$(GOLANGCILINT_VERSION)' ;\
	GOBIN=$(GOBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v$(GOLANGCILINT_VERSION) ;\
	echo 'Successfully installed' ;\
	}
GOLANGCILINT=$(GOBIN)/golangci-lint
endif

STATICCHECK_VERSION ?= 0.8.1
GLOBAL_STATICCHECK := $(shell which staticcheck)
GOBIN_STATICCHECK := $(shell which $(GOBIN)/staticcheck)

# `staticcheck -version` prints e.g. "staticcheck 2026.2.1 (0.8.1)"; the module version is in parentheses.
.PHONY: staticchecktool
staticchecktool:
ifeq ($(shell $(GLOBAL_STATICCHECK) -version 2>/dev/null | awk -F'[()]' '{print $$2}'), $(STATICCHECK_VERSION))
	@$(OK) staticcheck is already installed
STATICCHECK=$(GLOBAL_STATICCHECK)
else ifeq ($(shell $(GOBIN_STATICCHECK) -version 2>/dev/null | awk -F'[()]' '{print $$2}'), $(STATICCHECK_VERSION))
	@$(OK) staticcheck is already installed
STATICCHECK=$(GOBIN_STATICCHECK)
else
	@{ \
	set -e ;\
	echo 'installing staticcheck-$(STATICCHECK_VERSION)' ;\
	GOBIN=$(GOBIN) go install honnef.co/go/tools/cmd/staticcheck@v$(STATICCHECK_VERSION) ;\
	}
STATICCHECK=$(GOBIN)/staticcheck
endif

.PHONY: goimports
goimports:
ifeq (, $(shell which goimports))
	@{ \
	set -e ;\
	go install golang.org/x/tools/cmd/goimports@6546d82b229aa5bd9ebcc38b09587462e34b48b6 ;\
	}
GOIMPORTS=$(GOBIN)/goimports
else
GOIMPORTS=$(shell which goimports)
endif

CUE_VERSION ?= v0.14.1
.PHONY: installcue
installcue:
ifeq (, $(shell which cue))
	@{ \
	set -e ;\
	go install cuelang.org/go/cmd/cue@$(CUE_VERSION) ;\
	}
CUE=$(GOBIN)/cue
else
CUE=$(shell which cue)
endif

KUSTOMIZE_VERSION ?= 4.5.4
KUSTOMIZE = $(shell pwd)/bin/kustomize
.PHONY: kustomize
kustomize:
ifneq (, $(shell kustomize version | grep $(KUSTOMIZE_VERSION)))
KUSTOMIZE=$(shell which kustomize)
else ifneq (, $(shell $(KUSTOMIZE) version | grep $(KUSTOMIZE_VERSION)))
else
	@{ \
	set -eo pipefail ;\
    echo "installing kustomize-v$(KUSTOMIZE_VERSION) into $(shell pwd)/bin" ;\
    mkdir -p $(shell pwd)/bin ;\
    rm -f $(KUSTOMIZE) ;\
	curl -sS https://raw.githubusercontent.com/kubernetes-sigs/kustomize/master/hack/install_kustomize.sh | bash -s $(KUSTOMIZE_VERSION) $(shell pwd)/bin;\
	echo 'Install succeed' ;\
    }
endif

.PHONY: helmdoc
helmdoc:
ifeq (, $(shell which readme-generator))
	@{ \
	set -e ;\
	echo 'installing readme-generator-for-helm' ;\
	npm install -g @bitnami/readme-generator-for-helm ;\
	}
else
	@$(OK) readme-generator-for-helm is already installed
HELMDOC=$(shell which readme-generator)
endif

.PHONY: envtest
envtest: | $(LOCALBIN) ## Install setup-envtest locally unless it is already at ENVTEST_VERSION.
	@$(ENVTEST) version 2>/dev/null | grep -qx 'setup-envtest version: $(ENVTEST_VERSION)' || \
		GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(ENVTEST_VERSION)

.PHONY: tidy
tidy:
	go mod tidy

.PHONY: sync-crds
PKG_MODULE = github.com/kubevela/pkg # fetch common crds from the pkg repo instead of generating locally
sync-crds: ## Copy CRD from pinned module version in go.mod
	@moddir=$$(go mod download -json $(PKG_MODULE) 2>/dev/null | grep '"Dir"' | cut -d'"' -f4); \
	mkdir -p config/crd/base; \
	for file in $(COMMON_CRD_FILES); do \
		src="$$moddir/crds/$$file"; \
		cp -f "$$src" "config/crd/base/"; \
	done