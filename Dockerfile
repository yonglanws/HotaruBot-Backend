FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ournotes-cloud ./cmd/ournotes-cloud

FROM alpine:3.21
RUN addgroup -g 65532 -S app && adduser -u 65532 -S -G app app \
    && apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=build /out/ournotes-cloud /app/ournotes-cloud
RUN mkdir -p /data && chown -R 65532:65532 /data
USER 65532:65532
ENV LISTEN_ADDR=:8081 DATA_DIR=/data
EXPOSE 8081
VOLUME ["/data"]
ENTRYPOINT ["/app/ournotes-cloud"]
