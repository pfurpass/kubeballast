# Works with the classic builder and with BuildKit/buildx.
# Under buildx the build stage runs natively on BUILDPLATFORM and Go
# cross-compiles for TARGETOS/TARGETARCH, so multi-arch builds need no QEMU.
# The classic builder leaves these empty: the defaults build for the host.
ARG BUILDPLATFORM

# ---- build -------------------------------------------------------------
FROM --platform=${BUILDPLATFORM:-linux/amd64} golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src

# Dependency layer, cached as long as go.mod/go.sum don't change.
COPY go.mod go.sum* ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/kubeballast ./cmd/kubeballast

# ---- runtime -----------------------------------------------------------
# Static distroless: no shell, no package manager, CA certs included, uid 65532.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/kubeballast /kubeballast
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/kubeballast"]
