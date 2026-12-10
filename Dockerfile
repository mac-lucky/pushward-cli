ARG GO_VERSION=1.27.5

FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# Declared here, not above: a changed ARG invalidates every RUN after it,
# and the go mod download layer should survive a new version.
ARG VERSION=dev
ARG COMMIT_SHA=unknown
ARG BUILD_DATE=unknown
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT_SHA} -X main.buildDate=${BUILD_DATE}" \
    -o /pushward ./cmd/pushward

# The root variant of distroless/static, on purpose. This image is also the
# runtime of the pushward GitHub Action, and GitHub runs Docker actions as the
# image's user: anything but root cannot write $GITHUB_OUTPUT or the mounted
# workspace. The binary is a one-shot client with no listener. For plain
# docker run, pass --user 65532 to drop root.
FROM gcr.io/distroless/static-debian13@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a

ARG VERSION=dev
ARG COMMIT_SHA=unknown
ARG BUILD_DATE=unknown

LABEL org.opencontainers.image.title="pushward-cli" \
      org.opencontainers.image.description="Command-line client for PushWard notifications, Live Activities and widgets" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT_SHA}" \
      org.opencontainers.image.created="${BUILD_DATE}" \
      org.opencontainers.image.source="https://github.com/mac-lucky/pushward-cli" \
      org.opencontainers.image.licenses="MIT"

COPY --from=builder /pushward /pushward

ENTRYPOINT ["/pushward"]
