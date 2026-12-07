# syntax=docker/dockerfile:1
# The service: a static Go binary on Alpine. Alpine rather than
# distroless because the service applies the sandbox's git bundle to a
# clone of its own and pushes the agent's branch, so it needs git. Compose
# sets `user: "1000:1000"` so vault files get the same ownership as every
# other vault writer.
FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/scheff-coder ./cmd/scheff-coder

FROM alpine:3.22
LABEL org.opencontainers.image.source="https://github.com/scheff-of-staff/scheff-coder" \
      org.opencontainers.image.description="Coding agent for Scheff of Staff" \
      org.opencontainers.image.licenses="Apache-2.0"
RUN apk add --no-cache git ca-certificates && adduser -D -u 1000 coder
COPY --from=build /out/scheff-coder /scheff-coder
USER 1000:1000
EXPOSE 8080
ENTRYPOINT ["/scheff-coder"]
