# Image URL to use all building/pushing image targets
IMG ?= controller:latest

# Version and commit are stamped in at build time. Never hardcode a version
# string: git tags are the version.
PKG     := github.com/mnorrsken/kur8io
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -s -w -X $(PKG)/internal/version.Version=$(VERSION) -X $(PKG)/internal/version.Commit=$(COMMIT)
GOVULNCHECK_VERSION ?= v1.11.0
# Trivy, the same version as the CI and release workflows.
TRIVY ?= aquasec/trivy:0.76.2
# YEAR defines the year value used for substituting the YEAR placeholder in the boilerplate header.
YEAR ?= $(shell date +%Y)

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# CONTAINER_TOOL defines the container tool to be used for building images.
# Be aware that the target commands are only tested with Docker which is
# scaffolded by default. However, you might want to replace it to use other
# tools. (i.e. podman)
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk command is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	"$(CONTROLLER_GEN)" rbac:roleName=manager-role crd webhook paths="./api/v1alpha1/...;./internal/controller/..." output:crd:artifacts:config=config/crd/bases
	"$(CONTROLLER_GEN)" crd paths="./api/workloads/..." output:crd:artifacts:config=config/crd/workloads
	"$(CONTROLLER_GEN)" rbac:roleName=agent-role paths="./internal/agent/..." output:rbac:artifacts:config=config/rbac/agent

.PHONY: generate
.PHONY: proto
proto: buf protoc-gen-go protoc-gen-go-grpc ## Generate the plugin interface's Go code from proto/.
	"$(BUF)" generate

generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	"$(CONTROLLER_GEN)" object:headerFile="hack/boilerplate.go.txt",year=$(YEAR) paths="./..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: manifests generate fmt vet setup-envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

# TODO(user): To use a different vendor for e2e tests, modify the setup under 'tests/e2e'.
# The default setup assumes Kind is pre-installed and builds/loads the Manager Docker image locally.
# kubectl kuberc is disabled by default for test isolation; enable with:
# - KUBECTL_KUBERC=true
# CertManager is installed by default; skip with:
# - CERT_MANAGER_INSTALL_SKIP=true
KIND_CLUSTER ?= kur8io-test-e2e

.PHONY: setup-test-e2e
setup-test-e2e: ## Set up a Kind cluster for e2e tests if it does not exist
	@command -v $(KIND) >/dev/null 2>&1 || { \
		echo "Kind is not installed. Please install Kind manually."; \
		exit 1; \
	}
	@case "$$($(KIND) get clusters)" in \
		*"$(KIND_CLUSTER)"*) \
			echo "Kind cluster '$(KIND_CLUSTER)' already exists. Skipping creation." ;; \
		*) \
			echo "Creating Kind cluster '$(KIND_CLUSTER)'..."; \
			$(KIND) create cluster --name $(KIND_CLUSTER) ;; \
	esac

.PHONY: test-e2e
test-e2e: setup-test-e2e manifests generate fmt vet ## Run the e2e tests. Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) go test -tags=e2e ./test/e2e/ -v -ginkgo.v
	$(MAKE) cleanup-test-e2e

FAULT_CLUSTER ?= kur8io-fault
# An image that is in Docker already: the kind tests (test-e2e, test-fault,
# -ha, -cilium, -cnpg) then use it and build none. CI sets it.
PREBUILT_IMG ?=
FAULT_IMG ?= kur8io:fault
FAULT_SERVER_IMG ?= kur8io-fault-server:dev
# Extra go test flags for test-fault, such as -run or -skip to run a part of
# the suite (CI splits it in two jobs).
FAULT_ARGS ?=

.PHONY: test-fault
test-fault: ## Run the fault-injection tests on a fresh kind cluster, kept afterwards for debugging.
	@$(KIND) delete cluster --name $(FAULT_CLUSTER) >/dev/null 2>&1 || true
	$(KIND) create cluster --name $(FAULT_CLUSTER) --config test/fault/kind.yaml
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) $(FAULT_IMG),$(CONTAINER_TOOL) build -t $(FAULT_IMG) .)
	$(CONTAINER_TOOL) build -f test/fault/testserver/Dockerfile -t $(FAULT_SERVER_IMG) .
	$(KIND) load docker-image $(FAULT_IMG) $(FAULT_SERVER_IMG) --name $(FAULT_CLUSTER)
	KIND_CLUSTER=$(FAULT_CLUSTER) IMG=$(FAULT_IMG) FAULT_SERVER_IMG=$(FAULT_SERVER_IMG) go test -tags=fault ./test/fault/ -v -count=1 -timeout 150m $(FAULT_ARGS)

.PHONY: test-fault-ha
test-fault-ha: ## Run the fault-injection tests that need three control planes, on a fresh kind cluster.
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-ha >/dev/null 2>&1 || true
	$(KIND) create cluster --name $(FAULT_CLUSTER)-ha --config test/fault/kind-ha.yaml
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) $(FAULT_IMG),$(CONTAINER_TOOL) build -t $(FAULT_IMG) .)
	$(CONTAINER_TOOL) build -f test/fault/testserver/Dockerfile -t $(FAULT_SERVER_IMG) .
	$(KIND) load docker-image $(FAULT_IMG) $(FAULT_SERVER_IMG) --name $(FAULT_CLUSTER)-ha
	KIND_CLUSTER=$(FAULT_CLUSTER)-ha FAULT_TOPOLOGY=ha IMG=$(FAULT_IMG) FAULT_SERVER_IMG=$(FAULT_SERVER_IMG) go test -tags=fault ./test/fault/ -v -count=1 -timeout 60m

CILIUM_VERSION ?= 1.20.6

.PHONY: test-fault-cilium
test-fault-cilium: ## Run the Cilium fault tests on a fresh kind cluster with Cilium instead of kindnet.
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-cilium >/dev/null 2>&1 || true
	$(KIND) create cluster --name $(FAULT_CLUSTER)-cilium --config test/fault/kind-cilium.yaml
	@# A /28 per node, so TestCiliumIPAMExhausted can fill one. The agent's
	@# liveness probe waits 30 minutes, so Kuratio, not the kubelet, finds a
	@# hung agent in TestCiliumAgentHung. Policy maps with 256 entries, the
	@# least Cilium takes, so TestCiliumPolicyMapFull can fill one.
	helm --kube-context kind-$(FAULT_CLUSTER)-cilium install cilium cilium --repo https://helm.cilium.io \
		--version $(CILIUM_VERSION) -n kube-system --wait --timeout 10m \
		--set operator.replicas=1 --set ipam.mode=cluster-pool \
		--set ipam.operator.clusterPoolIPv4PodCIDRList={10.244.0.0/16} --set ipam.operator.clusterPoolIPv4MaskSize=28 \
		--set livenessProbe.failureThreshold=60 --set bpf.policyMapMax=256 --set prometheus.enabled=true
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) $(FAULT_IMG),$(CONTAINER_TOOL) build -t $(FAULT_IMG) .)
	$(CONTAINER_TOOL) build -f test/fault/testserver/Dockerfile -t $(FAULT_SERVER_IMG) .
	$(KIND) load docker-image $(FAULT_IMG) $(FAULT_SERVER_IMG) --name $(FAULT_CLUSTER)-cilium
	KIND_CLUSTER=$(FAULT_CLUSTER)-cilium FAULT_TOPOLOGY=cilium IMG=$(FAULT_IMG) FAULT_SERVER_IMG=$(FAULT_SERVER_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -timeout 60m $(FAULT_ARGS)

CNPG_VERSION ?= 1.31.0

.PHONY: test-fault-cnpg
test-fault-cnpg: ## Run the CloudNativePG fault tests on a fresh kind cluster with its operator.
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-cnpg >/dev/null 2>&1 || true
	$(KIND) create cluster --name $(FAULT_CLUSTER)-cnpg --config test/fault/kind.yaml
	kubectl --context kind-$(FAULT_CLUSTER)-cnpg apply --server-side \
		-f https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v$(CNPG_VERSION)/cnpg-$(CNPG_VERSION).yaml
	kubectl --context kind-$(FAULT_CLUSTER)-cnpg -n cnpg-system rollout status deployment/cnpg-controller-manager --timeout 5m
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) $(FAULT_IMG),$(CONTAINER_TOOL) build -t $(FAULT_IMG) .)
	$(KIND) load docker-image $(FAULT_IMG) --name $(FAULT_CLUSTER)-cnpg
	KIND_CLUSTER=$(FAULT_CLUSTER)-cnpg FAULT_TOPOLOGY=cnpg IMG=$(FAULT_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -timeout 90m -run '^TestCNPG'

METALLB_VERSION ?= 0.16.2
CERT_MANAGER_VERSION ?= 1.21.4
GATEWAY_API_VERSION ?= 1.7.0
NETWORKING_CONTEXT = kind-$(FAULT_CLUSTER)-networking

.PHONY: test-fault-networking
test-fault-networking: ## Run the fault tests of the domain networking on a fresh kind cluster with MetalLB, Traefik and cert-manager.
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-networking >/dev/null 2>&1 || true
	$(KIND) create cluster --name $(FAULT_CLUSTER)-networking --config test/fault/kind.yaml
	kubectl --context $(NETWORKING_CONTEXT) apply --server-side \
		-f https://raw.githubusercontent.com/metallb/metallb/v$(METALLB_VERSION)/config/manifests/metallb-frr-k8s.yaml \
		-f https://github.com/cert-manager/cert-manager/releases/download/v$(CERT_MANAGER_VERSION)/cert-manager.yaml \
		-f https://github.com/kubernetes-sigs/gateway-api/releases/download/v$(GATEWAY_API_VERSION)/standard-install.yaml
	@# Without these liveness probes Kuratio, not the kubelet, finds a hung
	@# speaker or Traefik.
	kubectl --context $(NETWORKING_CONTEXT) -n metallb-system patch daemonset speaker --type json \
		-p '[{"op":"remove","path":"/spec/template/spec/containers/0/livenessProbe"}]'
	helm --kube-context $(NETWORKING_CONTEXT) install traefik traefik --repo https://traefik.github.io/charts \
		-n traefik --create-namespace --set service.spec.type=ClusterIP --set providers.kubernetesGateway.enabled=true \
		--set gateway.enabled=false --set livenessProbe.failureThreshold=60
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) $(FAULT_IMG),$(CONTAINER_TOOL) build -t $(FAULT_IMG) .)
	$(KIND) load docker-image $(FAULT_IMG) --name $(FAULT_CLUSTER)-networking
	kubectl --context $(NETWORKING_CONTEXT) -n metallb-system rollout status daemonset/speaker --timeout 5m
	kubectl --context $(NETWORKING_CONTEXT) -n traefik rollout status deployment/traefik --timeout 5m
	kubectl --context $(NETWORKING_CONTEXT) -n cert-manager rollout status deployment/cert-manager-webhook --timeout 5m
	KIND_CLUSTER=$(FAULT_CLUSTER)-networking FAULT_TOPOLOGY=networking IMG=$(FAULT_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -timeout 90m $(or $(FAULT_ARGS),-run '^Test(MetalLB|BGP|FRR|KubeVIP|IngressController|Gateway|Certificate)')

ARGOCD_VERSION ?= 3.6.7
K8UP_VERSION ?= 2.16.1
K8UP_CHART_VERSION ?= 4.10.1
VELERO_CHART_VERSION ?= 12.2.6
VELERO_AWS_VERSION ?= 1.14.5
PLATFORM_CONTEXT = kind-$(FAULT_CLUSTER)-platform

.PHONY: test-fault-platform
test-fault-platform: ## Run the fault tests of cert-manager, Argo CD, K8up and Velero on a fresh kind cluster.
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-platform >/dev/null 2>&1 || true
	$(KIND) create cluster --name $(FAULT_CLUSTER)-platform --config test/fault/kind.yaml
	kubectl --context $(PLATFORM_CONTEXT) apply --server-side -f test/fault/platform.yaml \
		-f https://github.com/cert-manager/cert-manager/releases/download/v$(CERT_MANAGER_VERSION)/cert-manager.yaml \
		-f https://github.com/k8up-io/k8up/releases/download/v$(K8UP_VERSION)/k8up-crd.yaml
	@# Not a real key: the store lives only as long as this cluster.
	kubectl --context $(PLATFORM_CONTEXT) -n fault-platform create secret generic s3 --from-literal=user=fault --from-literal=key=fault-tests-only
	kubectl --context $(PLATFORM_CONTEXT) create namespace argocd
	kubectl --context $(PLATFORM_CONTEXT) -n argocd apply --server-side \
		-f https://raw.githubusercontent.com/argoproj/argo-cd/v$(ARGOCD_VERSION)/manifests/install.yaml
	helm --kube-context $(PLATFORM_CONTEXT) install k8up k8up --repo https://k8up-io.github.io/k8up \
		--version $(K8UP_CHART_VERSION) -n k8up --create-namespace
	helm --kube-context $(PLATFORM_CONTEXT) install velero velero --repo https://vmware-tanzu.github.io/helm-charts \
		--version $(VELERO_CHART_VERSION) -n velero --create-namespace -f test/fault/velero-values.yaml \
		--set 'initContainers[0].image=velero/velero-plugin-for-aws:v$(VELERO_AWS_VERSION)'
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) $(FAULT_IMG),$(CONTAINER_TOOL) build -t $(FAULT_IMG) .)
	$(KIND) load docker-image $(FAULT_IMG) --name $(FAULT_CLUSTER)-platform
	for ns in fault-platform cert-manager argocd k8up velero; do \
		kubectl --context $(PLATFORM_CONTEXT) -n $$ns wait deployment --all --for condition=Available --timeout 10m || exit 1; \
	done
	KIND_CLUSTER=$(FAULT_CLUSTER)-platform FAULT_TOPOLOGY=platform IMG=$(FAULT_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -timeout 90m $(or $(FAULT_ARGS),-run '^Test(CertManager|Issuer|ACME|ArgoCD|K8up|Velero|Platform)')

K3S_LAB_SERVER ?= 10.14.20.20
K3S_LAB_HOSTS ?= 10.14.20.20 10.14.20.21
K3S_LAB_USER ?= ubuntu
K3S_HA_KUBECONFIG ?= $(or $(TMPDIR),/tmp)/$(FAULT_CLUSTER)-k3s-ha.yaml

.PHONY: test-fault-workloads
test-fault-workloads: ## Run the fault tests of Kuratio Workloads on a fresh kind cluster.
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-workloads >/dev/null 2>&1 || true
	$(KIND) create cluster --name $(FAULT_CLUSTER)-workloads --config test/fault/kind.yaml
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) $(FAULT_IMG),$(CONTAINER_TOOL) build -t $(FAULT_IMG) .)
	$(KIND) load docker-image $(FAULT_IMG) --name $(FAULT_CLUSTER)-workloads
	KIND_CLUSTER=$(FAULT_CLUSTER)-workloads FAULT_TOPOLOGY=workloads IMG=$(FAULT_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -parallel 20 -timeout 40m -run '^TestWorkload' $(FAULT_ARGS)

.PHONY: test-fault-k3s
test-fault-k3s: ## Run the k3s fault tests on the lab VMs. Reset them first: bin/ansible-run cluster k3s-lab --tags reset (ansible workspace).
	$(CONTAINER_TOOL) build --platform linux/amd64 -t $(FAULT_IMG) .
	$(CONTAINER_TOOL) build --platform linux/amd64 -f test/fault/testserver/Dockerfile -t $(FAULT_SERVER_IMG) .
	for h in $(K3S_LAB_HOSTS); do \
		$(CONTAINER_TOOL) save $(FAULT_IMG) $(FAULT_SERVER_IMG) | ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new $(K3S_LAB_USER)@$$h sudo k3s ctr images import - || exit 1; \
	done
	FAULT_TOPOLOGY=k3s K3S_LAB_SERVER=$(K3S_LAB_SERVER) K3S_LAB_USER=$(K3S_LAB_USER) IMG=$(FAULT_IMG) FAULT_SERVER_IMG=$(FAULT_SERVER_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -timeout 150m

.PHONY: test-fault-k3s-ha
test-fault-k3s-ha: ## Run the fault tests that restart a k3s server, on three k3s servers in Docker.
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) $(FAULT_IMG),$(CONTAINER_TOOL) build -t $(FAULT_IMG) .)
	KUBECONFIG=$(K3S_HA_KUBECONFIG) test/fault/k3s-ha.sh up $(FAULT_CLUSTER)-k3s-ha $(FAULT_IMG)
	KUBECONFIG=$(K3S_HA_KUBECONFIG) KIND_CLUSTER=$(FAULT_CLUSTER)-k3s-ha FAULT_TOPOLOGY=k3s-ha IMG=$(FAULT_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -timeout 60m $(or $(FAULT_ARGS),-run '^TestK3sServer')

OKD_LAB_SERVER ?= 10.14.20.30
OKD_LAB_USER ?= core

.PHONY: test-fault-okd
test-fault-okd: ## Run the OVN-Kubernetes and OpenShift network fault tests on the OKD lab VM. Reset it first: bin/ansible-run cluster okd-lab --tags reset (ansible workspace).
	@# Under localhost/, the name podman gives an image without a registry.
	$(CONTAINER_TOOL) build --platform linux/amd64 -t localhost/$(FAULT_IMG) .
	$(CONTAINER_TOOL) save localhost/$(FAULT_IMG) | ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new $(OKD_LAB_USER)@$(OKD_LAB_SERVER) sudo podman load
	FAULT_TOPOLOGY=okd OKD_LAB_USER=$(OKD_LAB_USER) IMG=localhost/$(FAULT_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -timeout 120m -run '^Test(OVN|OVS|OpenShift)' $(FAULT_ARGS)

.PHONY: test-fault-workloads-okd
test-fault-workloads-okd: ## Run the fault tests of Kuratio Workloads on the OKD lab VM, with real Routes.
	$(CONTAINER_TOOL) build --platform linux/amd64 -t localhost/$(FAULT_IMG) .
	$(CONTAINER_TOOL) save localhost/$(FAULT_IMG) | ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new $(OKD_LAB_USER)@$(OKD_LAB_SERVER) sudo podman load
	FAULT_TOPOLOGY=workloads-okd IMG=localhost/$(FAULT_IMG) \
		go test -tags=fault ./test/fault/ -v -count=1 -parallel 20 -timeout 40m -run '^TestWorkload' $(FAULT_ARGS)

.PHONY: cleanup-test-fault
cleanup-test-fault: ## Delete the fault-injection clusters in Docker.
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-ha
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-cilium
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-networking
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-platform
	@$(KIND) delete cluster --name $(FAULT_CLUSTER)-workloads
	@test/fault/k3s-ha.sh down $(FAULT_CLUSTER)-k3s-ha

.PHONY: cleanup-test-e2e
cleanup-test-e2e: ## Tear down the Kind cluster used for e2e tests
	@$(KIND) delete cluster --name $(KIND_CLUSTER)

.PHONY: vuln
vuln: ## Check dependencies and stdlib for known vulnerabilities.
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: scan
scan: ## Trivy on the source tree and the image, as CI does (Docker).
	$(CONTAINER_TOOL) build -q -t kur8io:scan . >/dev/null
	$(CONTAINER_TOOL) run --rm -v $(HOME)/.cache/trivy:/root/.cache/trivy -v $(CURDIR):/src:ro $(TRIVY) fs --quiet \
		--scanners vuln,secret --ignore-unfixed --include-dev-deps --exit-code 1 --skip-dirs /src/bin --skip-dirs /src/web/node_modules /src
	$(CONTAINER_TOOL) run --rm -v $(HOME)/.cache/trivy:/root/.cache/trivy -v /var/run/docker.sock:/var/run/docker.sock $(TRIVY) \
		image --quiet --scanners vuln --ignore-unfixed --exit-code 1 kur8io:scan

.PHONY: verify
verify: test ui-test lint vuln helm-lint build ui ## The full local gate: tests, lint, vulnerabilities, chart, build.

CHART ?= charts/kur8io
WORKLOADS_CHART ?= charts/kur8io-workloads

.PHONY: helm-sync
helm-sync: manifests ## Copy the generated CRDs and the manager and agent roles into the charts, and the CRDs' schemas into the UI's made-up cluster. The generated files are the source of truth.
	@mkdir -p $(CHART)/crds $(CHART)/files
	rm -f $(CHART)/crds/*.yaml
	cp config/crd/bases/*.yaml $(CHART)/crds/
	cp config/rbac/role.yaml $(CHART)/files/manager-role.yaml
	cp config/rbac/agent/role.yaml $(CHART)/files/agent-role.yaml
	@mkdir -p $(WORKLOADS_CHART)/crds
	rm -f $(WORKLOADS_CHART)/crds/*.yaml
	cp config/crd/workloads/*.yaml $(WORKLOADS_CHART)/crds/
	go test ./internal/ui/fixture -run TestSchemas -update

.PHONY: reference
reference: ## Write docs/reference from pkg/catalog and the built-in rules. A test fails when the pages are old.
	go run ./hack/reference

.PHONY: helm-lint
helm-lint: helm-sync ## Lint the charts and check that they render.
	helm lint $(CHART)
	helm template kur8io $(CHART) --namespace kur8io-system > /dev/null
	helm template kur8io $(CHART) --namespace kur8io-system --set ui.enabled=true,ui.ingress.enabled=true \
		--set ui.auth.oidc.enabled=true,ui.auth.oidc.issuerURL=https://idp.example.com,ui.auth.oidc.clientID=c \
		--set ui.auth.oidc.redirectURL=https://ui.example.com/auth/callback > /dev/null
	helm lint $(WORKLOADS_CHART)
	helm template kur8io-workloads $(WORKLOADS_CHART) --namespace kur8io-workloads > /dev/null
	helm template kur8io-workloads $(WORKLOADS_CHART) --namespace kur8io-workloads \
		--set ui.enabled=true,ui.route.host=ui.example.com > /dev/null
	helm template kur8io-workloads $(WORKLOADS_CHART) --namespace kur8io-workloads \
		--set ui.enabled=true,ui.auth.openshift.enabled=false,ui.route.enabled=false \
		--set ui.auth.oidc.enabled=true,ui.auth.oidc.issuerURL=https://idp.example.com,ui.auth.oidc.clientID=c \
		--set ui.auth.oidc.clientSecret=s,ui.ingress.enabled=true,ui.ingress.hosts[0].host=ui.example.com \
		--set ui.ingress.hosts[0].paths[0].path=/,ui.ingress.hosts[0].paths[0].pathType=Prefix > /dev/null

.PHONY: lint
lint: golangci-lint ## Run golangci-lint linter
	"$(GOLANGCI_LINT)" run

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	"$(GOLANGCI_LINT)" run --fix

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	"$(GOLANGCI_LINT)" config verify

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build the manager, agent and workloads binaries.
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/manager ./cmd/manager
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/agent ./cmd/agent
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/workloads ./cmd/workloads

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host.
	go run ./cmd/manager

##@ Web UI

# Written by `npm ci`, again when the lock file changes.
web/node_modules: web/package-lock.json
	cd web && npm ci
	@touch web/node_modules

.PHONY: ui-web
ui-web: web/node_modules ## Build the web app that cmd/ui embeds.
	cd web && npm run build

.PHONY: ui
ui: ui-web ## Build the UI with its web app.
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/ui ./cmd/ui

.PHONY: ui-test
ui-test: web/node_modules ## Test the web app, and the UI's Go code with the race detector.
	go test -race ./cmd/ui ./internal/ui/...
	cd web && npm run check && npm test

.PHONY: ui-run
ui-run: ui ## Run the UI on http://localhost:8080 with the current kubeconfig, read-only.
	./bin/ui

.PHONY: ui-fixture
ui-fixture: ui ## Run the UI on http://localhost:8080 with a made-up cluster.
	./bin/ui -fixture

# UI_ARGS= reads the current kubeconfig.
UI_ARGS ?= -fixture
.PHONY: ui-dev
ui-dev: web/node_modules ## Run the UI with hot reload on http://localhost:5173, with a made-up cluster (UI_ARGS= for the current kubeconfig).
	go build -o bin/ui ./cmd/ui
	@trap 'kill 0' EXIT; ./bin/ui -listen 127.0.0.1:8080 $(UI_ARGS) & cd web && npm run dev

# Words that must never be in the UI (names of a real cluster). The list is
# outside the repository on purpose; without it the check is skipped.
LEAK_DENYLIST ?= $(HOME)/.config/kur8io-ui/leak-denylist

.PHONY: leakcheck
leakcheck: ## Look for names of a real cluster in the UI, its made-up cluster and its docs.
	@if [ -s "$(LEAK_DENYLIST)" ]; then \
		if git ls-files -z -co --exclude-standard -- cmd/ui internal/ui web docs/ui.md | xargs -0 grep -n -i -w -F -f "$(LEAK_DENYLIST)" -- 2>/dev/null; then \
			echo "leakcheck: names of a real cluster found (see above)"; exit 1; \
		else echo "leakcheck: ok"; fi; \
	else echo "leakcheck: no denylist at $(LEAK_DENYLIST), skipped"; fi

##@ Image

# If you wish to build the manager image targeting other platforms you can use the --platform flag.
# (i.e. docker build --platform linux/arm64). However, you must enable docker buildKit for it.
# More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# Override BASE_IMAGE to build from another registry, e.g.
# make docker-build IMG=<img> BASE_IMAGE=docker.io/library/golang:1.27-alpine
.PHONY: docker-build
docker-build: ## Build docker image with the manager.
	$(if $(PREBUILT_IMG),$(CONTAINER_TOOL) tag $(PREBUILT_IMG) ${IMG},$(CONTAINER_TOOL) build $(if $(BASE_IMAGE),--build-arg BASE_IMAGE=$(BASE_IMAGE)) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t ${IMG} .)

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

# PLATFORMS defines the target platforms for the manager image be built to provide support to multiple
# architectures. (i.e. make docker-buildx IMG=myregistry/mypoperator:0.0.1). To use this option you need to:
# - be able to use docker buildx. More info: https://docs.docker.com/build/buildx/
# - have enabled BuildKit. More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# - be able to push the image to your registry (i.e. if you do not set a valid value via IMG=<myregistry/image:<tag>> then the export will fail)
# To adequately provide solutions that are compatible with multiple platforms, you should consider using this option.
PLATFORMS ?= linux/arm64,linux/amd64,linux/s390x,linux/ppc64le
.PHONY: docker-buildx
docker-buildx: ## Build and push docker image for the manager for cross-platform support
	- $(CONTAINER_TOOL) buildx create --name kur8io-builder
	$(CONTAINER_TOOL) buildx use kur8io-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) $(if $(BASE_IMAGE),--build-arg BASE_IMAGE=$(BASE_IMAGE)) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --tag ${IMG} .
	- $(CONTAINER_TOOL) buildx rm kur8io-builder

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate a consolidated YAML with CRDs and deployment.
	mkdir -p dist
	cd config/manager && "$(KUSTOMIZE)" edit set image controller=${IMG}
	"$(KUSTOMIZE)" build config/default > dist/install.yaml

SAMPLE_PLUGIN_IMG ?= kur8io-plugin-sample:dev
.PHONY: sample-plugin
sample-plugin: ## Test the sample plugin (docs/plugins.md) and build its image. No other target does.
	go vet -tags sample ./examples/plugin-sample
	go test -tags sample -count=1 ./examples/plugin-sample
	$(CONTAINER_TOOL) build -f examples/plugin-sample/Dockerfile -t $(SAMPLE_PLUGIN_IMG) .

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" apply -f -; else echo "No CRDs to install; skipping."; fi

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -; else echo "No CRDs to delete; skipping."; fi

.PHONY: deploy
deploy: manifests kustomize ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	cd config/manager && "$(KUSTOMIZE)" edit set image controller=${IMG}
	"$(KUSTOMIZE)" build config/default | "$(KUBECTL)" apply -f -

.PHONY: undeploy
undeploy: kustomize ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	"$(KUSTOMIZE)" build config/default | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p "$(LOCALBIN)"

## Tool Binaries
KUBECTL ?= kubectl
KIND ?= kind
KUSTOMIZE ?= $(LOCALBIN)/kustomize
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
BUF ?= $(LOCALBIN)/buf
PROTOC_GEN_GO ?= $(LOCALBIN)/protoc-gen-go
PROTOC_GEN_GO_GRPC ?= $(LOCALBIN)/protoc-gen-go-grpc

## Tool Versions
KUSTOMIZE_VERSION ?= v5.8.1
CONTROLLER_TOOLS_VERSION ?= v0.22.0

#ENVTEST_VERSION is the controller-runtime version to use for setup-envtest, derived from go.mod
ENVTEST_VERSION ?= $(shell v='$(call gomodver,sigs.k8s.io/controller-runtime)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_VERSION manually (controller-runtime replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v")

#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell v='$(call gomodver,k8s.io/api)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_K8S_VERSION manually (k8s.io/api replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?[0-9]+\.([0-9]+).*/1.\1/')

GOLANGCI_LINT_VERSION ?= v2.16.0
BUF_VERSION ?= v1.76.0
PROTOC_GEN_GO_VERSION ?= $(call gomodver,google.golang.org/protobuf)
PROTOC_GEN_GO_GRPC_VERSION ?= v1.6.2
.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Download kustomize locally if necessary.
$(KUSTOMIZE): $(LOCALBIN)
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary.
$(CONTROLLER_GEN): $(LOCALBIN)
	$(call go-install-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen,$(CONTROLLER_TOOLS_VERSION))

.PHONY: setup-envtest
setup-envtest: envtest ## Download the binaries required for ENVTEST in the local bin directory.
	@echo "Setting up envtest binaries for Kubernetes version $(ENVTEST_K8S_VERSION)..."
	@"$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path || { \
		echo "Error: Failed to set up envtest binaries for version $(ENVTEST_K8S_VERSION)."; \
		exit 1; \
	}

.PHONY: envtest
envtest: $(ENVTEST) ## Download setup-envtest locally if necessary.
.PHONY: buf protoc-gen-go protoc-gen-go-grpc
buf: $(BUF) ## Download buf locally if necessary.
$(BUF): $(LOCALBIN)
	$(call go-install-tool,$(BUF),github.com/bufbuild/buf/cmd/buf,$(BUF_VERSION))
protoc-gen-go: $(PROTOC_GEN_GO) ## Download protoc-gen-go locally if necessary.
$(PROTOC_GEN_GO): $(LOCALBIN)
	$(call go-install-tool,$(PROTOC_GEN_GO),google.golang.org/protobuf/cmd/protoc-gen-go,$(PROTOC_GEN_GO_VERSION))
protoc-gen-go-grpc: $(PROTOC_GEN_GO_GRPC) ## Download protoc-gen-go-grpc locally if necessary.
$(PROTOC_GEN_GO_GRPC): $(LOCALBIN)
	$(call go-install-tool,$(PROTOC_GEN_GO_GRPC),google.golang.org/grpc/cmd/protoc-gen-go-grpc,$(PROTOC_GEN_GO_GRPC_VERSION))

$(ENVTEST): $(LOCALBIN)
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,$(ENVTEST_VERSION))

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))
	@test -f .custom-gcl.yml && { \
		echo "Building custom golangci-lint with plugins..." && \
		$(GOLANGCI_LINT) custom --destination $(LOCALBIN) --name golangci-lint-custom && \
		mv -f $(LOCALBIN)/golangci-lint-custom $(GOLANGCI_LINT); \
	} || true

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f "$(1)-$(3)" ] && [ "$$(readlink -- "$(1)" 2>/dev/null)" = "$(1)-$(3)" ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f "$(1)" ;\
GOBIN="$(LOCALBIN)" go install $${package} ;\
mv "$(LOCALBIN)/$$(basename "$(1)")" "$(1)-$(3)" ;\
} ;\
ln -sf "$$(realpath "$(1)-$(3)")" "$(1)"
endef

define gomodver
$(shell go list -m -f '{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}' $(1) 2>/dev/null)
endef
