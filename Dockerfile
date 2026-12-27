# syntax=docker/dockerfile:1

# Build stage. Runs on the build machine and cross-compiles for the target
# platform, so multi-arch builds (amd64, arm64, ...) work with buildx.
FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/icehls .

# Runtime stage: only the static binary. No shell, no package manager.
FROM scratch
COPY --from=build /out/icehls /usr/local/bin/icehls
VOLUME ["/config"]
EXPOSE 8080 8000
HEALTHCHECK --interval=30s --timeout=4s --start-period=5s CMD ["/usr/local/bin/icehls", "healthcheck", "-config", "/config/icehls.json"]
ENTRYPOINT ["/usr/local/bin/icehls", "-config", "/config/icehls.json"]
