# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/homelabrpc ./cmd/server

FROM alpine:3.22
RUN apk upgrade --no-cache
RUN adduser -D -u 10001 homelabrpc && mkdir -p /data && chown 10001:10001 /data
USER homelabrpc
WORKDIR /app
COPY --from=build /out/homelabrpc .
VOLUME /data
EXPOSE 8097
ENV DATA_DIR=/data
ENTRYPOINT ["/app/homelabrpc"]