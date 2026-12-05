# 標準ライブラリだけなので、静的に固めて scratch に載せる。
# ビルドはビルド機のアーキテクチャで行い、Go のクロスコンパイルで amd64・arm64 を作る。
FROM --platform=$BUILDPLATFORM golang:1.27-trixie@sha256:430985542100b871e108ccc00e8dcc5eef08ca14ee5825e98ebf563d8ffec4ee AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /bridge .

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /bridge /bridge
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/bridge"]
