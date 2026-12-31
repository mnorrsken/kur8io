# Build the web UI and the binaries
# Override BASE_IMAGE to build from another registry, e.g. docker.io/library/golang:1.27-alpine
ARG BASE_IMAGE=golang:1.27-alpine
# The builder runs on the build host's platform and cross-compiles, so a
# multi-arch build never runs Go under QEMU.
ARG BUILDPLATFORM

# The web UI is the same for every platform.
FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /workspace/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM ${BASE_IMAGE} AS builder

WORKDIR /workspace
# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum
# cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer
RUN go mod download

# Copy the Go source (relies on .dockerignore to filter)
COPY . .
COPY --from=web /workspace/internal/ui/web/dist/app internal/ui/web/dist/app

# Cross-compile for the target platform. TARGETOS and TARGETARCH are set by
# BuildKit from --platform.
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
RUN LDFLAGS="-s -w -X github.com/mnorrsken/kur8io/internal/version.Version=${VERSION} -X github.com/mnorrsken/kur8io/internal/version.Commit=${COMMIT}" && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o manager ./cmd/manager && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o agent ./cmd/agent && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o plugin-flannel ./cmd/plugin-flannel && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o plugin-cilium ./cmd/plugin-cilium && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o plugin-ovn ./cmd/plugin-ovn && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o plugin-ceph ./cmd/plugin-ceph && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o plugin-cnpg ./cmd/plugin-cnpg && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o workloads ./cmd/workloads && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "$LDFLAGS" -o ui ./cmd/ui

# One image for all binaries: the manager is the default entrypoint, the
# agent DaemonSet runs /agent, the plugin DaemonSets /plugin-<name>, Kuratio
# Workloads /workloads, the web UI /ui.
# Refer to https://github.com/GoogleContainerTools/distroless for more details
FROM gcr.io/distroless/static-debian13:nonroot
WORKDIR /
COPY --from=builder /workspace/manager /workspace/agent /workspace/plugin-flannel /workspace/plugin-cilium /workspace/plugin-ovn /workspace/plugin-ceph /workspace/plugin-cnpg /workspace/workloads /workspace/ui ./
USER 65532:65532

ENTRYPOINT ["/manager"]
