# The build stage runs on the host platform and cross-compiles, so multi-arch images
# (linux/amd64, linux/arm64) build without emulation.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X github.com/master2sid2/nginx-uri-checker/internal/version.Version=${VERSION}" \
    -o /out/app ./cmd/nginx-uri-checker

FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION=dev
LABEL org.opencontainers.image.title="nginx-uri-checker" \
      org.opencontainers.image.description="Explains step by step how nginx handles a request with your configuration" \
      org.opencontainers.image.source="https://github.com/master2sid2/nginx-uri-checker" \
      org.opencontainers.image.url="https://github.com/master2sid2/nginx-uri-checker" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/app /app
ENV NGINX_URI_CHECKER_LISTEN=:8095
EXPOSE 8095
USER 65532:65532
HEALTHCHECK --interval=30s --timeout=5s CMD ["/app", "healthcheck"]
ENTRYPOINT ["/app"]
CMD ["serve"]
