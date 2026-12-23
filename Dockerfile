# The web app
FROM --platform=$BUILDPLATFORM oven/bun:1-alpine AS ui
WORKDIR /src
COPY ui/package.json ui/bun.lock ui/
RUN cd ui && bun install --frozen-lockfile
COPY ui ui
RUN mkdir -p internal/web/dist && cd ui && bun build.ts

# One static program with the web app inside
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY --from=ui /src/internal/web/dist internal/web/dist
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /vocero ./cmd/vocero
RUN mkdir /data

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /vocero /vocero
COPY --from=build --chown=65532:65532 /data /data
USER 65532
ENV VOCERO_ADDR=:4180 VOCERO_DATA=/data
VOLUME /data
EXPOSE 4180
HEALTHCHECK --interval=30s --timeout=3s CMD ["/vocero", "health"]
ENTRYPOINT ["/vocero"]
CMD ["serve"]
