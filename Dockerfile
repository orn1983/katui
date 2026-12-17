FROM --platform=$BUILDPLATFORM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
WORKDIR /src
ENV GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY internal ./internal
COPY cmd/katui-web ./cmd/katui-web
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN --network=none CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -mod=readonly -trimpath -ldflags="-s -w -X github.com/orn1983/katui/internal/katui.version=${VERSION}" \
    -o /out/katui-web ./cmd/katui-web

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS runtime
COPY --from=build /out/katui-web /katui-web
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/katui-web"]
