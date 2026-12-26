FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ournotes-cloud ./cmd/ournotes-cloud

FROM alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab
RUN addgroup -g 65532 -S app && adduser -u 65532 -S -G app app \
    && apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=build /out/ournotes-cloud /app/ournotes-cloud
COPY LICENSE /app/LICENSE
RUN mkdir -p /data && chown -R 65532:65532 /data
USER 65532:65532
ENV LISTEN_ADDR=:8081 DATA_DIR=/data
EXPOSE 8081
VOLUME ["/data"]
STOPSIGNAL SIGTERM
ENTRYPOINT ["/app/ournotes-cloud"]
