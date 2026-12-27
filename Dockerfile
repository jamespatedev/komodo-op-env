# Build a static binary on the build host's platform, for the target's.
FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/komodo-op-env .

# 1password/op:2.44.0 (Debian, op at /usr/local/bin/op, runs as opuser, uid 999).
FROM 1password/op:2.44.0@sha256:c10e5bcacebcfe076103a1346db6844b40951ddefb6c9c74b0f54ef7c0892a53
COPY --from=build /out/komodo-op-env /usr/local/bin/komodo-op-env
WORKDIR /work
USER opuser
ENTRYPOINT ["/usr/local/bin/komodo-op-env"]
