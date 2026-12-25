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

# 1password/op:2.43.0 (Debian, op at /usr/local/bin/op, runs as opuser, uid 999).
FROM 1password/op:2.43.0@sha256:8e751969bdf5aa4e809486b1c49f5aff7ef342e0e4eabe7abbfc233c22543524
COPY --from=build /out/komodo-op-env /usr/local/bin/komodo-op-env
WORKDIR /work
USER opuser
ENTRYPOINT ["/usr/local/bin/komodo-op-env"]
