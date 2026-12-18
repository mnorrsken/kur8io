# The fault tests' webhook and aggregated API server. Build from the
# repository root: docker build -f test/fault/testserver/Dockerfile .
ARG BASE_IMAGE=golang:1.27-alpine
ARG BUILDPLATFORM
FROM --platform=$BUILDPLATFORM ${BASE_IMAGE} AS builder
WORKDIR /workspace
COPY go.mod go.mod
COPY test/fault/testserver/main.go main.go
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w" -o faultserver main.go

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=builder /workspace/faultserver /faultserver
USER 65532:65532
ENTRYPOINT ["/faultserver"]
