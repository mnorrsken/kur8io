# The sample plugin. Build from the repository root: make sample-plugin
ARG BASE_IMAGE=golang:1.27-alpine
ARG BUILDPLATFORM
FROM --platform=$BUILDPLATFORM ${BASE_IMAGE} AS builder
WORKDIR /workspace
COPY go.mod go.sum ./
RUN go mod download
COPY pkg pkg
COPY examples examples
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -tags sample -trimpath -ldflags "-s -w" -o plugin-sample ./examples/plugin-sample

FROM gcr.io/distroless/static-debian13
COPY --from=builder /workspace/plugin-sample /plugin-sample
ENTRYPOINT ["/plugin-sample"]
